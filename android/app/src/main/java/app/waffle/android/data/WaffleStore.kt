package app.waffle.android.data

import android.content.Context
import android.util.Log
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.StringList
import app.waffle.core.mobile.WaffleClient
import app.waffle.core.mobile.Conversation as CoreConversation
import app.waffle.core.mobile.Person as CorePerson
import app.waffle.core.mobile.Round as CoreRound
import app.waffle.core.mobile.Waffle as CoreWaffle
import java.io.File
import java.time.LocalDate
import java.time.ZoneId
import java.time.ZoneOffset
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

// The screens' models, filled from the core's views and nothing else. Every
// rule (new, your turn, rounds, quiet days, seen state) lives in the core; this
// file only maps structs and holds the two lists both tabs read.
//
// The models are @Immutable (every field is a val of an immutable value), so a
// reload that returns equal data lets Compose skip the rows that did not change
// instead of redrawing every screen.

/// One account as a screen shows it. The viewer's name and photo are the
/// profile's, everyone else's are the core's.
@Immutable
data class Person(
    val id: String,
    val name: String,
    val photoPath: String?,
    /// The person's zone. A zone from their profile that does not parse reads
    /// as UTC, as the core api says a reader must treat it.
    val timeZone: ZoneId,
    val handle: String? = null,
)

/// One waffle as the screens play and draw it.
@Immutable
data class Waffle(
    val id: String,
    val conversationId: String,
    val author: Person,
    val createdAtMs: Long,
    val durationMs: Long,
    /// "demo:<clip>.mp4" for a bundled demo clip, else the app's own file
    /// (spec/core-api.md, wave 3a).
    val localPath: String,
)

@Immutable
data class Conversation(
    val id: String,
    /// The core's title rules, already applied: a group's name, or a 1:1's
    /// peer handle.
    val title: String,
    val kind: Kind,
    /// Everyone but me, in the core's order.
    val members: List<Person>,
    /// The effective schedule, bit 0 Sunday (core `DaysMask`).
    val daysMask: Long,
    val sinceMs: Long,
    val latest: Waffle?,
) {
    enum class Kind { Direct, Group }
}

/// How far into its current round a conversation is (core `Turn`).
@Immutable
data class Turn(
    val conversation: Conversation,
    val peerSent: Boolean,
    val sentCount: Long,
    val total: Long,
)

/// One due day's waffles, newest first (core `Round`).
@Immutable
data class Round(
    val startMs: Long,
    val current: Boolean,
    val waffles: List<Waffle>,
    val myTurnPending: Boolean,
)

@Immutable
data class ConversationDetail(
    val conversation: Conversation,
    val rounds: List<Round>,
)

/// The Today screen at one moment (core `TodayView`).
@Immutable
data class TodayData(
    val new: List<Waffle>,
    val yourTurn: List<Turn>,
    val quiet: Boolean,
    val nextDueMs: Long,
    val nextDue: List<Conversation>,
    val recent: List<Waffle>,
)

/// How far a read of the cache has got. A failed open or seed cannot end on its
/// own, so the screens have to tell it apart from a read still in flight.
enum class LoadState { Loading, Loaded, Failed }

/// WaffleStore is the app's one handle on the core's client: it opens the cache,
/// seeds the demo data, and turns the core's views into the models above. It
/// holds no rules of its own (AGENTS.md).
///
/// Every core call blocks, so they all run off the main thread; the results
/// land in Compose state the screens read.
class WaffleStore(context: Context, private val preferences: Preferences) {
    private val appContext = context.applicationContext
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val mutex = Mutex()

    @Volatile
    private var client: WaffleClient? = null

    /// The viewer of the cache: the signed-in session's DID, or the demo one
    /// while there is no session to name.
    var viewerDID: String by mutableStateOf(DEMO_VIEWER_DID)
        private set

    /// Today and Friends are app-wide state: watching and sending change both,
    /// and the player and Record read them too.
    var today: TodayData? by mutableStateOf(null)
        private set
    var conversations: List<Conversation> by mutableStateOf(emptyList())
        private set

    // What the last read returned, kept so a tap can open the player on its
    // first frame instead of waiting on another core read: each New
    // conversation's unseen waffles in the core's play order, and every waffle
    // the screens have shown, by id. Both are replaced on every read.
    private var unseenByConversation: Map<String, List<Waffle>> = emptyMap()
    private var publishedKey: ReadKey? = null
    private var shown: Map<String, Waffle> = emptyMap()

    // Every conversation's screen as of the last read, so opening one draws its
    // rounds on the first frame. Android rounds contain no seen flags,
    // so watching a clip alone never needs to reload the entire history.
    private val details = mutableStateMapOf<String, ConversationDetail>()
    private var detailsJob: Job? = null
    // Assign versions under the cache mutex, apply them on main. A watch
    // can overtake a send on dispatch and must carry its refresh forward.
    private var readVersion = 0L
    private var detailVersion = 0L
    private var appliedVersion = 0L
    private var appliedDetailVersion = 0L

    /// What the screens draw in place of data they do not have yet, or cannot
    /// get at all.
    var loadState: LoadState by mutableStateOf(LoadState.Loading)
        private set

    /// The viewer as the screens draw them: the profile's name and photo.
    val me: Person
        get() = Person(
            id = viewerDID,
            name = preferences.displayName,
            photoPath = preferences.photoPath,
            timeZone = preferences.timeZone,
            handle = preferences.handle,
        )

    /// The zone the day rules are read in, and every "there" clock is measured
    /// from: the profile's.
    val zone: ZoneId get() = preferences.timeZone

    // Nothing is seeded or read while signed out: the screens that would show it
    // are behind the sign-in graph.
    private var signedIn = false

    // The viewer start last read for, so a repeated start is a no-op. Not the
    // open client: prewarm opens that before any viewer is known.
    private class Session(val did: String)
    private data class ReadKey(val session: Session, val date: LocalDate, val zoneId: String)

    @Volatile
    private var session: Session? = null

    // seededFor is the viewer, day and zone the cache was last seeded for, since
    // the demo's days are built from all three: any of them changing reseeds,
    // while a plain refresh does not.
    private var seededFor: ReadKey? = null

    /// start follows the session: a signed-in DID opens the client and seeds the
    /// demo data, a signed-out app drops what it showed.
    fun start(viewerDID: String?) {
        signedIn = viewerDID != null
        if (viewerDID == null) {
            session = null
            this.viewerDID = DEMO_VIEWER_DID
            today = null
            conversations = emptyList()
            unseenByConversation = emptyMap()
            publishedKey = null
            shown = emptyMap()
            detailsJob?.cancel()
            details.clear()
            loadState = LoadState.Loading
            return
        }
        if (viewerDID == session?.did) return
        session = Session(viewerDID)
        this.viewerDID = viewerDID
        refresh()
    }

    /// prewarm opens the core's cache ahead of the first read, so at launch it
    /// overlaps the session load instead of following it. Opening needs no
    /// viewer; seeding still waits for start.
    fun prewarm() {
        scope.launch(Dispatchers.IO) {
            mutex.withLock { if (client == null) client = open() }
        }
    }

    /// refresh reloads both tabs from the cache. It is also the foreground hook:
    /// returning on a new day reseeds, so a phone left open overnight opens on
    /// today's waffles.
    fun refresh() {
        if (!signedIn) return
        scope.launch { reload() }
    }

    /// retry is the Today screen's Retry: the same read as refresh, with the
    /// spinner back while it runs.
    fun retry() {
        if (!signedIn) return
        loadState = LoadState.Loading
        scope.launch { reload() }
    }

    /// conversation is one conversation as the screens show it, or null when the
    /// cache does not know it.
    fun conversation(id: String): Conversation? = conversations.firstOrNull { it.id == id }

    /// One conversation's screen as of the last read, or null before it is in.
    fun detailNow(id: String): ConversationDetail? = details[id]

    /// loadDetail reads one conversation's screen now, for a conversation the
    /// lists have not reached yet.
    suspend fun loadDetail(id: String) {
        readDetail(id)?.let { details[id] = it }
    }

    // readDetail is one conversation's screen: its rounds, newest first.
    private suspend fun readDetail(id: String): ConversationDetail? = withContext(Dispatchers.IO) {
        val client = client ?: return@withContext null
        val detail = runCatching { client.conversation(id, nowMs(), zone.id) }
            .onFailure { Log.w(TAG, "could not read conversation $id", it) }
            .getOrNull() ?: return@withContext null
        ConversationDetail(
            conversation = detail.getConversation().toModel(client),
            rounds = detail.getRounds().map { it.toModel(client) },
        )
    }

    /// The unseen waffles of a conversation on Today's New row as of the last
    /// read, or null when that read did not include them.
    fun unseenNow(conversationID: String): List<Waffle>? {
        val currentZone = zone
        val current = session ?: return null
        if (publishedKey != ReadKey(current, LocalDate.now(currentZone), currentZone.id)) return null
        return unseenByConversation[conversationID]
    }

    /// The waffles in the order given if the last read returned all of them,
    /// else null; the player starts from these and reads the core otherwise.
    fun wafflesNow(ids: List<String>): List<Waffle>? =
        ids.map { shown[it] ?: return null }

    /// unseen is a conversation's New thumbnail: the waffles it opens, in play
    /// order.
    suspend fun unseen(conversationID: String): List<Waffle> = withContext(Dispatchers.IO) {
        val client = client ?: return@withContext emptyList()
        runCatching { client.unseen(conversationID, nowMs(), zone.id) }
            .onFailure { Log.w(TAG, "could not read unseen waffles", it) }
            .getOrNull()
            ?.map { it.toModel(client) }
            .orEmpty()
    }

    /// waffles turns a playlist's IDs into waffles in the order given.
    suspend fun waffles(ids: List<String>): List<Waffle> = withContext(Dispatchers.IO) {
        val client = client ?: return@withContext emptyList()
        val wanted = StringList()
        ids.forEach { wanted.add(it) }
        client.waffles(wanted)?.map { it.toModel(client) }.orEmpty()
    }

    /// markSeen records watched waffles, which is how the player clears New.
    fun markSeen(ids: List<String>) {
        if (ids.isEmpty()) return
        scope.launch {
            // Seen state is a write like any other, so it and the read that shows
            // it are one locked step.
            val views = onCache { cache ->
                val watched = StringList()
                ids.forEach { watched.add(it) }
                runCatching { cache.markSeen(watched) }
                    .onFailure { Log.w(TAG, "could not mark seen", it) }
                readViews(cache, seenOnly = true)
            }
            publish(views)
        }
    }

    /// addLocalWaffle adds the recording the viewer just sent, so the
    /// conversation leaves Your turn at once. The file must outlive the call:
    /// it is the only copy of the waffle until sending exists.
    suspend fun addLocalWaffle(
        conversationID: String,
        file: File,
        durationMs: Long,
        aspectWidth: Long,
        aspectHeight: Long,
    ): Boolean {
        var added = false
        val views = onCache { cache ->
            added = runCatching {
                cache.addLocalWaffle(
                    conversationID,
                    file.absolutePath,
                    nowMs(),
                    durationMs,
                    aspectWidth,
                    aspectHeight,
                )
            }.onFailure { Log.w(TAG, "could not add the recording", it) }.isSuccess
            // The read that reports the send stays in the same locked step as the
            // write, so a new-day reseed cannot come between them and drop it.
            readViews(cache)
        }
        publish(views)
        return added
    }

    // reload opens the client when it is not open yet, seeds the demo data on a
    // new viewer or day, then reads both screens from one cache.
    private suspend fun reload() = publish(onCache { cache -> readViews(cache) })

    // onCache is the one door to the cache: opening it, seeding it, changing it
    // and reading it back all happen under the same mutex, so a send and a
    // foreground reseed cannot interleave. Null means the cache could not be had.
    private suspend fun <T> onCache(block: (WaffleClient) -> T): T? {
        val current = session ?: return null
        return withContext(Dispatchers.IO) {
            mutex.withLock {
                if (current !== session) return@withLock null
                val cache = client ?: open() ?: return@withLock null
                client = cache
                if (!seedIfNeeded(cache, current)) return@withLock null
                block(cache)
            }
        }
    }

    // publish lands one locked read in the screens' state. A read that failed
    // keeps the last good state rather than blanking it; only a first read with
    // nothing to fall back on becomes a failure.
    private fun publish(loaded: Loaded?) {
        if (!signedIn) return
        if (loaded == null) {
            // Nothing new to show: a cache that cannot be had leaves screens that
            // already have data alone, and only a first read becomes a failure.
            loadState = if (today == null) LoadState.Failed else LoadState.Loaded
            return
        }
        if (loaded.key.session !== session || loaded.version <= appliedVersion) return
        appliedVersion = loaded.version
        publishedKey = loaded.key
        loaded.today?.let { today = it }
        conversations = loaded.conversations
        unseenByConversation = loaded.unseen
        shown = loaded.shown
        if (appliedDetailVersion != loaded.detailVersion) {
            appliedDetailVersion = loaded.detailVersion
            refreshDetails(conversations.map { it.id })
        }
        loadState = if (today == null) LoadState.Failed else LoadState.Loaded
    }

    // refreshDetails re-reads each conversation's screen after the lists have
    // landed, one at a time off the lock, so Today never waits on them. A newer
    // read replaces an older one still running.
    private fun refreshDetails(ids: List<String>) {
        detailsJob?.cancel()
        detailsJob = scope.launch {
            ids.forEach { id -> readDetail(id)?.let { details[id] = it } }
            details.keys.retainAll(ids.toSet())
        }
    }

    // readViews is the read both tabs come from; call it with the lock held.
    // It also reads what each New tile opens, in the core's play order, so a
    // tap on one plays at once (unseenNow).
    private fun readViews(cache: WaffleClient, seenOnly: Boolean = false): Loaded {
        readVersion++
        if (!seenOnly) detailVersion = readVersion
        val key = checkNotNull(seededFor)
        val now = nowMs()
        val today = runCatching { cache.today(now, key.zoneId) }
            .onFailure { Log.w(TAG, "could not read Today", it) }
            .getOrNull()
            ?.toModel(cache)
        val unseen = today?.new.orEmpty().map { it.conversationId }.distinct().associateWith { id ->
            runCatching { cache.unseen(id, now, key.zoneId) }
                .onFailure { Log.w(TAG, "could not read unseen waffles", it) }
                .getOrNull()
                ?.map { it.toModel(cache) }
                .orEmpty()
        }
        return Loaded(
            key = key,
            version = readVersion,
            detailVersion = detailVersion,
            today = today,
            conversations = cache.conversations()?.map { it.toModel(cache) }.orEmpty(),
            unseen = unseen,
        )
    }

    private class Loaded(
        val key: ReadKey,
        val version: Long,
        val detailVersion: Long,
        val today: TodayData?,
        val conversations: List<Conversation>,
        val unseen: Map<String, List<Waffle>>,
    ) {
        val shown = buildMap<String, Waffle> {
            fun add(waffle: Waffle?) {
                if (waffle != null) put(waffle.id, waffle)
            }
            today?.let { view ->
                view.new.forEach(::add)
                view.recent.forEach(::add)
                view.yourTurn.forEach { add(it.conversation.latest) }
                view.nextDue.forEach { add(it.latest) }
            }
            conversations.forEach { add(it.latest) }
            unseen.values.forEach { it.forEach(::add) }
        }
    }

    private fun open(): WaffleClient? = runCatching {
        Mobile.openWaffleClient(File(appContext.filesDir, CACHE_DIR).absolutePath)
    }.onFailure { Log.w(TAG, "could not open the waffle cache", it) }.getOrNull()

    // seedIfNeeded loads the demo data (spec/core-api.md, wave 3a) on launch and
    // whenever the calendar day has moved on in the viewer's zone.
    private fun seedIfNeeded(client: WaffleClient, current: Session): Boolean {
        val currentZone = zone
        val key = ReadKey(current, LocalDate.now(currentZone), currentZone.id)
        if (seededFor == key) return true
        return runCatching {
            client.loadSample(current.did, preferences.handle, nowMs(), key.zoneId)
        }.onSuccess {
            seededFor = key
            detailVersion = readVersion + 1
        }
            .onFailure { Log.w(TAG, "could not seed the demo data", it) }
            .isSuccess
    }

    private fun nowMs(): Long = System.currentTimeMillis()

    // MARK: - Core models to the screens' models (call off the main thread)

    private fun CoreWaffle.toModel(client: WaffleClient): Waffle = Waffle(
        id = getID(),
        conversationId = getConversationID(),
        author = personOf(client, getAuthorDID()),
        createdAtMs = getCreatedAtMs(),
        durationMs = getDurationMs(),
        localPath = getLocalPath(),
    )

    private fun CoreConversation.toModel(client: WaffleClient): Conversation = Conversation(
        id = getID(),
        title = getDisplayName(),
        kind = if (getKind() == "direct") Conversation.Kind.Direct else Conversation.Kind.Group,
        members = getMembers().map { personOf(client, it.getDID()) },
        daysMask = getDaysMask(),
        sinceMs = getSinceMs(),
        latest = getLatest()?.toModel(client),
    )

    private fun CoreRound.toModel(client: WaffleClient): Round = Round(
        startMs = getStartMs(),
        current = getCurrent(),
        waffles = getWaffles().map { it.toModel(client) },
        myTurnPending = getMyTurnPending(),
    )

    private fun app.waffle.core.mobile.TodayView.toModel(client: WaffleClient): TodayData = TodayData(
        new = getNew().map { it.toModel(client) },
        yourTurn = getYourTurn().map { turn ->
            Turn(
                conversation = turn.getConversation().toModel(client),
                peerSent = turn.getPeerSent(),
                sentCount = turn.getSentCount(),
                total = turn.getTotal(),
            )
        },
        quiet = getQuiet(),
        nextDueMs = getNextDueMs(),
        nextDue = getNextDue().map { it.toModel(client) },
        recent = getRecent().map { it.toModel(client) },
    )

    private fun personOf(client: WaffleClient, did: String): Person {
        if (did == viewerDID) return me
        val person = client.person(did)
            ?: return Person(did, did, null, ZoneOffset.UTC)
        return person.toModel()
    }

    private fun CorePerson.toModel(): Person {
        val displayName = getDisplayName()
        val handle = getHandle()
        return Person(
            id = getDID(),
            name = displayName.ifBlank { handle.ifBlank { getDID() } },
            photoPath = getAvatarPath().ifBlank { null },
            // A peer's zone comes from their profile and may not parse.
            timeZone = runCatching { ZoneId.of(getTimeZone()) }.getOrDefault(ZoneOffset.UTC),
            handle = handle.ifBlank { null },
        )
    }

    private companion object {
        const val TAG = "WaffleStore"
        // The cache lives beside the app's other files, never in it.
        const val CACHE_DIR = "waffle-cache"

        // Without a session there is still a viewer to seed, so the screens have
        // something to draw.
        const val DEMO_VIEWER_DID = "did:demo:robin"
    }
}

// The gomobile lists are Len()/Get(i) wrappers; these turn one into a Kotlin
// list of whatever the caller maps it to.
private fun <T> app.waffle.core.mobile.WaffleList.map(transform: (CoreWaffle) -> T): List<T> =
    (0 until len().toInt()).map { transform(get(it.toLong())) }

private fun <T> app.waffle.core.mobile.TurnList.map(
    transform: (app.waffle.core.mobile.Turn) -> T,
): List<T> = (0 until len().toInt()).map { transform(get(it.toLong())) }

private fun <T> app.waffle.core.mobile.PersonList.map(transform: (CorePerson) -> T): List<T> =
    (0 until len().toInt()).map { transform(get(it.toLong())) }

private fun <T> app.waffle.core.mobile.ConversationList.map(
    transform: (CoreConversation) -> T,
): List<T> = (0 until len().toInt()).map { transform(get(it.toLong())) }

private fun <T> app.waffle.core.mobile.RoundList.map(transform: (CoreRound) -> T): List<T> =
    (0 until len().toInt()).map { transform(get(it.toLong())) }
