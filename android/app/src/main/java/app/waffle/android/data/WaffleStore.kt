package app.waffle.android.data

import android.content.Context
import android.util.Log
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateMapOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.auth.SessionCoordinatorHolder
import app.waffle.android.auth.SessionRecord
import app.waffle.android.upload.UploadQueueCoordinator
import app.waffle.core.mobile.Keyring
import app.waffle.core.mobile.Listener
import app.waffle.core.mobile.MediaSource
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Session as CoreSession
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
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

@Immutable
data class Person(
    val id: String,
    val name: String,
    val photoPath: String?,
    val timeZone: ZoneId,
    val handle: String? = null,
)

@Immutable
data class Waffle(
    val id: String,
    val conversationId: String,
    val author: Person,
    val createdAtMs: Long,
    val durationMs: Long,
    val localPath: String,
    val mediaKind: String = MEDIA_KIND_LOCAL,
    val posterCid: String = "",
    val aspectWidth: Long = 0L,
    val aspectHeight: Long = 0L,
) {
    val isEncryptedRemote: Boolean get() = mediaKind == MEDIA_KIND_ENCRYPTED

    companion object {
        const val MEDIA_KIND_ENCRYPTED = "encrypted"
        const val MEDIA_KIND_PLAIN = "plain"
        const val MEDIA_KIND_LOCAL = "local"
    }
}

@Immutable
data class Conversation(
    val id: String,
    val title: String,
    val kind: Kind,
    val members: List<Person>,
    val daysMask: Long,
    val sinceMs: Long,
    val latest: Waffle?,
) {
    enum class Kind { Direct, Group }
}

@Immutable
data class Turn(
    val conversation: Conversation,
    val peerSent: Boolean,
    val sentCount: Long,
    val total: Long,
)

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

@Immutable
data class TodayData(
    val new: List<Waffle>,
    val yourTurn: List<Turn>,
    val quiet: Boolean,
    val nextDueMs: Long,
    val nextDue: List<Conversation>,
    val recent: List<Waffle>,
)

@Immutable
data class PendingUpload(
    val id: String,
    val conversationId: String,
    val state: String,
    val completedSteps: Long,
    val totalSteps: Long,
    val createdAtMs: Long,
    val lastError: String,
) {
    /// Core's UploadManager marks permanently rejected uploads as state=="failed"
    /// and currently has no retry/reset API; transiently retrying jobs stay in
    /// "pending"/"uploading" even if lastError carries the previous retry reason.
    val isFailed: Boolean get() = state == "failed"
}

enum class LoadState { Loading, Loaded, Failed }

enum class KeyringStatus { Loading, Ready, RecoveryRequired, Failed }

/// WaffleStore is the app's handle on the core's WaffleClient and observes the
/// process-wide UploadQueueCoordinator for pending background uploads.
///
/// In live mode (startLive), it wires NewWaffleClient + KeystoreSigner +
/// per-account cache + Keyring + foreground Sync(). It NEVER seeds sample data
/// for signed-in accounts.
class WaffleStore(
    context: Context,
    private val preferences: Preferences,
    private val authRepository: AuthRepository? = null,
    private val keyringStore: KeyringStore = KeyringStore(context.applicationContext.filesDir),
    private val uploadQueueCoordinator: UploadQueueCoordinator? = null,
    private val sessionCoordinatorHolder: SessionCoordinatorHolder? =
        (context.applicationContext as? WaffleApplication)?.sessionCoordinatorHolder,
) {
    private val appContext = context.applicationContext
    private val coreSetup = appContext as? WaffleApplication
    private val profileRepository = ProfileRepository(appContext, sessionCoordinatorHolder)
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    private val mutex = Mutex()

    @Volatile
    private var client: WaffleClient? = null

    @Volatile
    private var keyring: Keyring? = null

    var viewerDID: String by mutableStateOf("")
        private set

    var isDemoMode: Boolean by mutableStateOf(false)
        private set

    var today: TodayData? by mutableStateOf(null)
        private set

    var conversations: List<Conversation> by mutableStateOf(emptyList())
        private set

    var pendingUploads: List<PendingUpload> by mutableStateOf(emptyList())
        private set

    var syncing: Boolean by mutableStateOf(false)
        private set

    var syncError: String? by mutableStateOf(null)
        private set

    var loadState: LoadState by mutableStateOf(LoadState.Loading)
        private set

    var keyringStatus: KeyringStatus by mutableStateOf(KeyringStatus.Loading)
        private set

    var keyringError: String? by mutableStateOf(null)
        private set

    private var unseenByConversation: Map<String, List<Waffle>> = emptyMap()
    private var publishedKey: ReadKey? = null
    private var shown: Map<String, Waffle> = emptyMap()

    private val details = mutableStateMapOf<String, ConversationDetail>()
    private var detailsJob: Job? = null
    private var syncJob: Job? = null
    private var profileHydrateJob: Job? = null
    private var startJob: Job? = null
    private var teardownJob: Job? = null
    private var keyringSetupJob: Job? = null
    private var keyringPublicationJob: Job? = null
    private val keyringPublicationMutex = Mutex()
    private var declarationPublishedFor: ActiveMode? = null
    private val memberKeysPublished = mutableSetOf<String>()


    private var readVersion = 0L
    private var detailVersion = 0L
    private var appliedVersion = 0L
    private var appliedDetailVersion = 0L

    init {
        if (uploadQueueCoordinator != null) {
            scope.launch {
                uploadQueueCoordinator.pendingUploads.collect { jobs ->
                    if (activeMode is ActiveMode.Live) {
                        pendingUploads = jobs
                    } else {
                        pendingUploads = emptyList()
                    }
                }
            }
        }
    }

    internal val conversationInvites: ConversationInviteFlow = ConversationInviteFlow(
        object : ConversationInviteActions {
            override suspend fun startDirect(handleOrDID: String): Result<Conversation> =
                this@WaffleStore.startDirectConversation(handleOrDID)

            override suspend fun acceptInvitation(conversationID: String): Result<Conversation> =
                this@WaffleStore.acceptConversationInvitation(conversationID)
        },
    )

    val me: Person
        get() {
            val resolvedName = preferences.displayName.ifBlank {
                preferences.handle.ifBlank { viewerDID.ifBlank { "You" } }
            }
            return Person(
                id = viewerDID,
                name = resolvedName,
                photoPath = preferences.photoPath,
                timeZone = preferences.timeZone,
                handle = preferences.handle.ifBlank { null },
            )
        }

    val zone: ZoneId get() = preferences.timeZone

    private sealed class ActiveMode {
        abstract val did: String

        class Live(
            val session: SessionRecord,
            val onSessionRotated: (SessionRecord) -> Unit,
            val onReauthRequired: (String, String) -> Unit,
        ) : ActiveMode() {
            override val did: String get() = session.did

            @Volatile
            var latestRefreshToken: String = session.refreshToken

            @Volatile
            var recoveryBackupJson: ByteArray? = null
        }

        class Demo(override val did: String) : ActiveMode()
    }

    private data class ReadKey(val mode: ActiveMode, val date: LocalDate, val zoneId: String)

    @Volatile
    private var activeMode: ActiveMode? = null

    private var demoSeededFor: ReadKey? = null

    fun startLive(
        session: SessionRecord?,
        onSessionRotated: (SessionRecord) -> Unit = {},
        onReauthRequired: (String, String) -> Unit = { _, _ -> },
    ) {
        if (session == null) {
            stop()
            return
        }
        val current = activeMode as? ActiveMode.Live
        if (current != null && current.session.did == session.did && current.session.keyAlias == session.keyAlias) {
            return
        }
        resetStateForSwitch(teardownUploads = false)
        val next = ActiveMode.Live(session, onSessionRotated, onReauthRequired)
        activeMode = next
        viewerDID = session.did
        isDemoMode = false
        preferences.setAccount(session.did, demo = false)
        loadState = LoadState.Loading
        startJob = scope.launch {
            val opened = openLiveClients(next)
            if (activeMode !== next) return@launch
            if (!opened) {
                loadState = LoadState.Failed
                syncError = "Could not open your account cache."
                return@launch
            }
            publish(onActiveClient(next) { cache -> readViews(cache, next) })
            triggerSync(next)
            hydrateLiveProfile(next)
        }
    }

    fun startDemo(viewerDID: String = DEMO_VIEWER_DID) {
        val current = activeMode as? ActiveMode.Demo
        if (current != null && current.did == viewerDID) return
        resetStateForSwitch(teardownUploads = true)
        val next = ActiveMode.Demo(viewerDID)
        activeMode = next
        this.viewerDID = viewerDID
        isDemoMode = true
        preferences.setAccount(viewerDID, demo = true)
        loadState = LoadState.Loading
        startJob = scope.launch {
            publish(onActiveClient(next) { cache -> readViews(cache, next) })
        }
    }

    fun stop() {
        resetStateForSwitch(teardownUploads = true)
        viewerDID = ""
        isDemoMode = false
        preferences.setAccount(null, demo = false)
        loadState = LoadState.Loading
    }

    private fun resetStateForSwitch(teardownUploads: Boolean) {
        val previousDid = activeMode?.did
        activeMode = null
        demoSeededFor = null
        today = null
        conversations = emptyList()
        pendingUploads = emptyList()
        unseenByConversation = emptyMap()
        publishedKey = null
        shown = emptyMap()
        syncing = false
        syncError = null
        startJob?.cancel()
        startJob = null
        detailsJob?.cancel()
        detailsJob = null
        syncJob?.cancel()
        syncJob = null
        profileHydrateJob?.cancel()
        profileHydrateJob = null
        keyringSetupJob?.cancel()
        keyringSetupJob = null
        keyringPublicationJob?.cancel()
        keyringPublicationJob = null
        declarationPublishedFor = null
        memberKeysPublished.clear()
        keyringStatus = KeyringStatus.Loading
        keyringError = null
        details.clear()
        val oldClient = client
        client = null
        keyring = null
        val prevTeardown = teardownJob
        teardownJob = scope.launch(Dispatchers.IO) {
            prevTeardown?.join()
            mutex.withLock {
                try { oldClient?.attachKeyring(null) } catch (_: Exception) {}
                try { oldClient?.close() } catch (_: Exception) {}
            }
            if (teardownUploads) {
                uploadQueueCoordinator?.onSignedOut()
            }
            if (!previousDid.isNullOrBlank()) {
                File(File(appContext.filesDir, "staging"), AccountScope.accountKey(previousDid))
                    .deleteRecursively()
            }
        }
    }

    fun refresh() {
        val mode = activeMode ?: return
        scope.launch {
            publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
            if (mode is ActiveMode.Live) {
                uploadQueueCoordinator?.refreshPending()
                triggerSync(mode)
            }
        }
    }

    fun retry() {
        val mode = activeMode ?: return
        syncError = null
        if (today == null) loadState = LoadState.Loading
        scope.launch {
            if (mode is ActiveMode.Live && client == null) {
                val opened = openLiveClients(mode)
                if (activeMode !== mode) return@launch
                if (!opened) {
                    loadState = LoadState.Failed
                    return@launch
                }
            }
            publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
            if (mode is ActiveMode.Live) {
                uploadQueueCoordinator?.refreshPending()
                triggerSync(mode)
            }
        }
    }

    fun syncNow() {
        val mode = activeMode as? ActiveMode.Live ?: return
        triggerSync(mode)
    }

    private fun triggerSync(mode: ActiveMode.Live) {
        if (syncJob?.isActive == true) return
        syncJob = scope.launch {
            if (activeMode !== mode) return@launch
            syncing = true
            syncError = null
            val result = withContext(Dispatchers.IO) {
                val activeClient = mutex.withLock {
                    if (activeMode !== mode) null else client
                } ?: return@withContext Result.failure<Unit>(IllegalStateException("Client not open"))
                runCatching { activeClient.sync() }
            }
            if (activeMode !== mode) return@launch
            syncing = false
            result.onSuccess {
                publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
                val activeClient = mutex.withLock { if (activeMode === mode) client else null }
                val kr = keyring
                if (activeClient != null && kr != null && keyringStatus == KeyringStatus.Ready) {
                    scheduleKeyringPublication(mode, activeClient)
                }
            }.onFailure { err ->
                Log.w(TAG, "foreground sync failed", err)
                val ex = err as? Exception
                if (ex != null && Mobile.isReauthRequired(ex)) {
                    mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
                } else {
                    syncError = err.message?.takeIf { it.isNotBlank() } ?: "Couldn’t sync right now."
                    if (today == null) {
                        publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
                    }
                }
            }
        }
    }

    private fun hydrateLiveProfile(mode: ActiveMode.Live) {
        profileHydrateJob?.cancel()
        profileHydrateJob = scope.launch {
            val result = profileRepository.fetchProfile(mode.session.did)
            if (activeMode !== mode) return@launch
            result.onSuccess { profile ->
                if (profile.handle.isNotBlank() && preferences.handle.isBlank()) {
                    preferences.handle = profile.handle
                }
                if (!profile.fromBluesky) {
                    if (profile.displayName.isNotBlank() && preferences.displayName.isBlank()) {
                        preferences.displayName = profile.displayName
                    }
                    if (profile.timeZone.isNotBlank() && !preferences.autoTimeZone) {
                        preferences.timeZoneId = profile.timeZone
                    }
                }
            }.onFailure { err ->
                Log.w(TAG, "profile hydration failed", err)
            }
        }
    }

    // Builds the live client on the process-wide SessionCoordinator (shared with
    // UploadManager and ProfileClient), then re-checks activeMode === mode under
    // the mutex before committing. Any client built for a superseded mode is
    // closed immediately so it can never leak.
    private suspend fun openLiveClients(mode: ActiveMode.Live): Boolean = withContext(Dispatchers.IO) {
        teardownJob?.join()
        if (activeMode !== mode) return@withContext false
        coreSetup?.awaitCoreSetup()
        if (activeMode !== mode) return@withContext false
        val holder = sessionCoordinatorHolder ?: return@withContext false
        val coord = holder.acquire(mode.session) ?: return@withContext false
        val cacheDir = AccountScope.cacheDir(appContext.filesDir, mode.session.did)
        cacheDir.mkdirs()

        val listener = object : Listener {
            override fun sessionChanged(updated: CoreSession?) {
                if (updated == null) return
                val record = SessionRecord.fromCore(updated, mode.session.keyAlias)
                scope.launch {
                    if (activeMode === mode) {
                        mode.latestRefreshToken = record.refreshToken
                        mode.onSessionRotated(record)
                    }
                }
            }

            override fun dataChanged(changeScope: String?) {
                scope.launch {
                    if (activeMode !== mode) return@launch
                    publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
                }
            }
        }

        val openedClient = runCatching {
            Mobile.newWaffleClientWithCoordinator(
                coord,
                cacheDir.absolutePath,
                listener,
            )
        }.onFailure { Log.w(TAG, "could not open live WaffleClient", it) }
            .getOrNull() ?: return@withContext false

        var unlockedKeyring: Keyring? = null
        var localKeyringError: String? = null
        if (keyringStore.hasLocalKeyring(mode.session.did)) {
            runCatching { keyringStore.loadExisting(mode.session.did) }
                .onSuccess { unlockedKeyring = it }
                .onFailure {
                    Log.w(TAG, "could not unlock saved keyring", it)
                    localKeyringError = it.message?.takeIf { msg -> msg.isNotBlank() }
                        ?: "Could not unlock your saved account keys."
                }
        }
        if (unlockedKeyring != null) {
            openedClient.attachKeyring(unlockedKeyring)
        }

        val committed = mutex.withLock {
            if (activeMode !== mode) {
                try { openedClient.attachKeyring(null) } catch (_: Exception) {}
                try { openedClient.close() } catch (_: Exception) {}
                false
            } else {
                val previous = client
                client = openedClient
                keyring = unlockedKeyring
                if (previous != null && previous !== openedClient) {
                    try { previous.attachKeyring(null) } catch (_: Exception) {}
                    try { previous.close() } catch (_: Exception) {}
                }
                true
            }
        }
        if (!committed) return@withContext false
        if (activeMode !== mode) return@withContext false

        uploadQueueCoordinator?.activateAccount(
            session = mode.session,
            keyring = unlockedKeyring,
            isStillActive = { activeMode === mode },
        )
        when {
            unlockedKeyring != null -> {
                setKeyringState(mode, KeyringStatus.Ready, null)
                scheduleKeyringPublication(mode, openedClient)
            }
            localKeyringError != null -> {
                setKeyringState(mode, KeyringStatus.Failed, localKeyringError)
            }
            else -> {
                setKeyringState(mode, KeyringStatus.Loading, null)
                keyringSetupJob?.cancel()
                keyringSetupJob = scope.launch(Dispatchers.IO) {
                    setupMissingLocalKeyring(mode, openedClient)
                }
            }
        }
        activeMode === mode
    }

    private suspend fun setKeyringState(mode: ActiveMode, status: KeyringStatus, error: String?) {
        withContext(Dispatchers.Main.immediate) {
            if (activeMode === mode) {
                keyringStatus = status
                keyringError = error
            }
        }
    }

    // Missing local keyring: fetch the personal-space backup. If a backup exists
    // this account must recover explicitly with its recovery key/passphrase; we
    // never silently generate replacement keys. Only a confirmed-absent backup
    // means this is a new account and may generate keys.
    private suspend fun setupMissingLocalKeyring(mode: ActiveMode.Live, activeClient: WaffleClient) =
        withContext(Dispatchers.IO) {
            if (activeMode !== mode) return@withContext
            val did = mode.session.did
            val fetched = runCatching {
                activeClient.fetchKeyBackup()
            }
            if (activeMode !== mode) return@withContext
            fetched.onSuccess { backup ->
                mode.recoveryBackupJson = backup
                setKeyringState(mode, KeyringStatus.RecoveryRequired, null)
            }.onFailure { err ->
                if (err is Exception && Mobile.isReauthRequired(err)) {
                    scope.launch { mode.onReauthRequired(did, mode.session.keyAlias) }
                } else if (isKeyBackupNotFoundError(err)) {
                    runCatching { keyringStore.createNew(did) }
                        .onSuccess { kr ->
                            val attached = mutex.withLock {
                                if (activeMode !== mode) {
                                    false
                                } else {
                                    keyring = kr
                                    activeClient.attachKeyring(kr)
                                    true
                                }
                            }
                            if (attached) {
                                uploadQueueCoordinator?.attachKeyringIfMatching(
                                    did,
                                    mode.session.keyAlias,
                                    kr,
                                )
                                setKeyringState(mode, KeyringStatus.Ready, null)
                                scheduleKeyringPublication(mode, activeClient)
                                withContext(Dispatchers.Main.immediate) {
                                    if (activeMode === mode) triggerSync(mode)
                                }
                            }
                        }
                        .onFailure { e ->
                            Log.w(TAG, "could not create account keyring", e)
                            setKeyringState(
                                mode,
                                KeyringStatus.Failed,
                                e.message?.takeIf { it.isNotBlank() }
                                    ?: "Could not create your account keys.",
                            )
                        }
                } else {
                    Log.w(TAG, "could not fetch account key backup", err)
                    setKeyringState(
                        mode,
                        KeyringStatus.Failed,
                        "Could not check for an existing key backup. Retry without replacing your keys.",
                    )
                }
            }
        }

    suspend fun recoverKeyringWithRecoveryKey(recoveryKeyText: String): Result<Unit> =
        recoverKeyring { did, backup ->
            keyringStore.restoreWithRecoveryKeyText(did, recoveryKeyText, backup)
        }

    suspend fun recoverKeyringWithPassphrase(passphrase: String): Result<Unit> =
        recoverKeyring { did, backup ->
            keyringStore.restoreWithPassphrase(did, passphrase, backup)
        }

    private suspend fun recoverKeyring(block: (String, ByteArray) -> Keyring): Result<Unit> =
        withContext(Dispatchers.IO) {
            val mode = activeMode as? ActiveMode.Live
                ?: return@withContext Result.failure(
                    IllegalStateException("Sign in before recovering account keys."),
                )
            val activeClient = mutex.withLock { if (activeMode === mode) client else null }
                ?: return@withContext Result.failure(
                    IllegalStateException("Your account is still opening. Try again."),
                )
            try {
                val backup = mode.recoveryBackupJson ?: activeClient.fetchKeyBackup().also {
                    mode.recoveryBackupJson = it
                }
                val kr = block(mode.session.did, backup)
                val attached = mutex.withLock {
                    if (activeMode !== mode) {
                        false
                    } else {
                        keyring = kr
                        activeClient.attachKeyring(kr)
                        true
                    }
                }
                if (!attached) {
                    throw IllegalStateException("The account changed while restoring keys.")
                }
                uploadQueueCoordinator?.attachKeyringIfMatching(
                    mode.session.did,
                    mode.session.keyAlias,
                    kr,
                )
                setKeyringState(mode, KeyringStatus.Ready, null)
                scheduleKeyringPublication(mode, activeClient)
                withContext(Dispatchers.Main.immediate) {
                    if (activeMode === mode) triggerSync(mode)
                }
                Result.success(Unit)
            } catch (e: Exception) {
                Log.w(TAG, "keyring recovery failed", e)
                if (e is Exception && Mobile.isReauthRequired(e)) {
                    scope.launch { mode.onReauthRequired(mode.session.did, mode.session.keyAlias) }
                }
                setKeyringState(
                    mode,
                    if (keyringStatus == KeyringStatus.RecoveryRequired) {
                        KeyringStatus.RecoveryRequired
                    } else {
                        KeyringStatus.Failed
                    },
                    e.message?.takeIf { it.isNotBlank() } ?: "Could not restore your account keys.",
                )
                Result.failure(e)
            }
        }

    fun retryKeyringSetup() {
        val mode = activeMode as? ActiveMode.Live ?: return
        scope.launch {
            if (keyringStatus == KeyringStatus.Ready) return@launch
            setKeyringState(mode, KeyringStatus.Loading, null)
            withContext(Dispatchers.IO) {
                val activeClient = mutex.withLock { if (activeMode === mode) client else null }
                    ?: return@withContext
                val did = mode.session.did
                if (keyringStore.hasLocalKeyring(did)) {
                    runCatching { keyringStore.loadExisting(did) }
                        .onSuccess { kr ->
                            val attached = mutex.withLock {
                                if (activeMode !== mode) {
                                    false
                                } else {
                                    keyring = kr
                                    activeClient.attachKeyring(kr)
                                    true
                                }
                            }
                            if (attached) {
                                uploadQueueCoordinator?.attachKeyringIfMatching(
                                    did,
                                    mode.session.keyAlias,
                                    kr,
                                )
                                setKeyringState(mode, KeyringStatus.Ready, null)
                                scheduleKeyringPublication(mode, activeClient)
                                withContext(Dispatchers.Main.immediate) {
                                    if (activeMode === mode) triggerSync(mode)
                                }
                            }
                        }
                        .onFailure { e ->
                            setKeyringState(
                                mode,
                                KeyringStatus.Failed,
                                e.message?.takeIf { it.isNotBlank() }
                                    ?: "Could not unlock your saved account keys.",
                            )
                        }
                } else {
                    setupMissingLocalKeyring(mode, activeClient)
                }
            }
        }
    }

    suspend fun recoveryKeyText(): Result<String> = withContext(Dispatchers.IO) {
        val mode = activeMode as? ActiveMode.Live
            ?: return@withContext Result.failure(IllegalStateException("Sign in first."))
        val text = keyringStore.recoveryKeyText(mode.session.did)
            ?: return@withContext Result.failure(
                IllegalStateException("No saved recovery key on this device."),
            )
        Result.success(text)
    }

    // Publishes the account's declaration, sealed keyBackup and one memberKey
    // per known conversation, retrying missing items on later syncs.
    private fun scheduleKeyringPublication(
        mode: ActiveMode.Live,
        activeClient: WaffleClient,
    ) {
        if (activeMode !== mode) return
        keyringPublicationJob?.cancel()
        keyringPublicationJob = scope.launch(Dispatchers.IO) {
            keyringPublicationMutex.withLock {
                if (activeMode !== mode) return@withLock
                val did = mode.session.did
                try {
                    if (declarationPublishedFor !== mode) {
                        activeClient.publishDeclaration()
                        val backup = keyringStore.backupJsonForPublish(did)
                            ?: throw IllegalStateException("Local key backup is missing.")
                        activeClient.publishKeyBackup(backup)
                        if (activeMode === mode) declarationPublishedFor = mode
                    }
                    val convs = runCatching { activeClient.conversations() }.getOrNull()
                    if (convs != null) {
                        for (i in 0 until convs.len().toInt()) {
                            if (activeMode !== mode) return@withLock
                            val id = convs.get(i.toLong())?.getID().orEmpty()
                            if (id.isBlank() || id in memberKeysPublished) continue
                            activeClient.publishMemberKey(id)
                            memberKeysPublished.add(id)
                        }
                    }
                    withContext(Dispatchers.Main.immediate) {
                        if (activeMode === mode && keyringStatus == KeyringStatus.Ready) {
                            keyringError = null
                        }
                    }
                } catch (e: Exception) {
                    Log.w(TAG, "keyring publication failed", e)
                    val ex = e as? Exception
                    if (ex != null && Mobile.isReauthRequired(ex)) {
                        scope.launch { mode.onReauthRequired(did, mode.session.keyAlias) }
                    } else {
                        withContext(Dispatchers.Main.immediate) {
                            if (activeMode === mode) {
                                keyringError = e.message?.takeIf { it.isNotBlank() }
                                    ?: "Could not publish your encryption keys yet."
                            }
                        }
                    }
                }
            }
        }
    }

    // StartDirect and Accept both update the core cache and notify listeners;
    // publishing here makes the new conversation visible before the UI opens it.
    // Deduplication and access checks stay in the core (one 1:1 per DID pair).
    private suspend fun startDirectConversation(handleOrDID: String): Result<Conversation> =
        runConversationAction("startDirect") { client -> client.startDirect(handleOrDID) }

    private suspend fun acceptConversationInvitation(conversationID: String): Result<Conversation> =
        runConversationAction("acceptInvitation") { client -> client.accept(conversationID) }

    private suspend fun runConversationAction(
        label: String,
        action: (WaffleClient) -> CoreConversation,
    ): Result<Conversation> {
        val mode = activeMode as? ActiveMode.Live
            ?: return Result.failure(
                IllegalStateException("Sign in to start or accept conversations."),
            )
        val result = withContext(Dispatchers.IO) {
            val activeClient = mutex.withLock { if (activeMode === mode) client else null }
                ?: return@withContext Result.failure<CoreConversation>(
                    IllegalStateException("Your account is still opening. Try again."),
                )
            runCatching { action(activeClient) }
        }
        val conversation = result.getOrElse { err ->
            Log.w(TAG, "$label failed", err)
            val ex = err as? Exception
            if (ex != null && Mobile.isReauthRequired(ex)) {
                mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
            }
            return Result.failure(err)
        }
        if (activeMode !== mode) {
            return Result.failure(
                IllegalStateException("The account changed while updating conversations."),
            )
        }
        publish(onActiveClient(mode) { cache -> readViews(cache, mode) })
        val activeClient = mutex.withLock { if (activeMode === mode) client else null }
            ?: return Result.failure(
                IllegalStateException("Your account is still opening. Try again."),
            )
        if (keyringStatus == KeyringStatus.Ready) {
            scheduleKeyringPublication(mode, activeClient)
        }
        triggerSync(mode)
        return Result.success(conversation.toModel(activeClient))
    }

    fun conversation(id: String): Conversation? = conversations.firstOrNull { it.id == id }

    fun detailNow(id: String): ConversationDetail? = details[id]

    suspend fun loadDetail(id: String) {
        readDetail(id)?.let { details[id] = it }
    }

    private suspend fun readDetail(id: String): ConversationDetail? = withContext(Dispatchers.IO) {
        val activeClient = client ?: return@withContext null
        val detail = runCatching { activeClient.conversation(id, nowMs(), zone.id) }
            .onFailure { Log.w(TAG, "could not read conversation $id", it) }
            .getOrNull() ?: return@withContext null
        ConversationDetail(
            conversation = detail.getConversation().toModel(activeClient),
            rounds = detail.getRounds().map { it.toModel(activeClient) },
        )
    }

    fun unseenNow(conversationID: String): List<Waffle>? {
        val currentZone = zone
        val current = activeMode ?: return null
        if (publishedKey != ReadKey(current, LocalDate.now(currentZone), currentZone.id)) return null
        return unseenByConversation[conversationID]
    }

    fun wafflesNow(ids: List<String>): List<Waffle>? =
        ids.map { shown[it] ?: return null }

    suspend fun unseen(conversationID: String): List<Waffle> = withContext(Dispatchers.IO) {
        val activeClient = client ?: return@withContext emptyList()
        runCatching { activeClient.unseen(conversationID, nowMs(), zone.id) }
            .onFailure { Log.w(TAG, "could not read unseen waffles", it) }
            .getOrNull()
            ?.map { it.toModel(activeClient) }
            .orEmpty()
    }

    suspend fun waffles(ids: List<String>): List<Waffle> = withContext(Dispatchers.IO) {
        val activeClient = client ?: return@withContext emptyList()
        val wanted = StringList()
        ids.forEach { wanted.add(it) }
        activeClient.waffles(wanted)?.map { it.toModel(activeClient) }.orEmpty()
    }

    /// Records watched waffles. Runs network PushReadState off the store mutex
    /// so cache reads/account switches are never blocked, and propagates
    /// IsReauthRequired to the auth flow.
    fun markSeen(ids: List<String>) {
        if (ids.isEmpty()) return
        val mode = activeMode ?: return
        scope.launch {
            val activeClient = withContext(Dispatchers.IO) {
                mutex.withLock { if (activeMode === mode) client else null }
            } ?: return@launch
            val watched = StringList()
            ids.forEach { watched.add(it) }
            val err = withContext(Dispatchers.IO) {
                runCatching {
                    if (mode is ActiveMode.Live) {
                        activeClient.markSeenAndSync(watched)
                    } else {
                        activeClient.markSeen(watched)
                    }
                }.exceptionOrNull()
            }
            if (err != null) {
                Log.w(TAG, "markSeen failed", err)
                val ex = err as? Exception
                if (mode is ActiveMode.Live && ex != null && Mobile.isReauthRequired(ex)) {
                    mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
                    return@launch
                }
            }
            publish(onActiveClient(mode) { cache -> readViews(cache, mode, seenOnly = true) })
        }
    }

    /// Fetches and opens a verified encrypted remote waffle via OpenRemoteMedia,
    /// propagating IsReauthRequired to the auth flow.
    suspend fun openRemoteMedia(waffleID: String): Result<MediaSource> {
        val mode = activeMode
        val result = withContext(Dispatchers.IO) {
            val activeClient = mutex.withLock { if (activeMode === mode) client else null }
                ?: return@withContext Result.failure<MediaSource>(
                    IllegalStateException("Sign in to play remote videos."),
                )
            runCatching {
                if (mode is ActiveMode.Live) {
                    activeClient.openRemoteMedia(waffleID)
                } else {
                    activeClient.openRemoteMedia(waffleID)
                }
            }
        }
        result.onFailure { err ->
            val ex = err as? Exception
            if (mode is ActiveMode.Live && ex != null && Mobile.isReauthRequired(ex)) {
                mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
            }
        }
        return result
    }

    suspend fun addDemoLocalWaffle(
        conversationID: String,
        file: File,
        durationMs: Long,
        aspectWidth: Long,
        aspectHeight: Long,
    ): Boolean {
        val mode = activeMode as? ActiveMode.Demo ?: return false
        var added = false
        val views = onActiveClient(mode) { cache ->
            added = runCatching {
                cache.addLocalWaffle(
                    conversationID,
                    file.absolutePath,
                    nowMs(),
                    durationMs,
                    aspectWidth,
                    aspectHeight,
                )
            }.onFailure { Log.w(TAG, "could not add demo recording", it) }.isSuccess
            readViews(cache, mode)
        }
        publish(views)
        return added
    }

    /// Seals staged segmented media via the single process-wide
    /// UploadQueueCoordinator and enqueues WorkManager transfer.
    suspend fun queueEncryptedUpload(
        conversationID: String,
        stagingDir: File,
        aspectWidth: Long,
        aspectHeight: Long,
    ): Result<String> {
        val mode = activeMode as? ActiveMode.Live
            ?: return Result.failure(IllegalStateException("Sign in to send videos."))
        if (keyringStatus != KeyringStatus.Ready || keyring == null) {
            return Result.failure(
                IllegalStateException("Restore your account keys in Settings before sending videos."),
            )
        }
        val coordinator = uploadQueueCoordinator
            ?: return Result.failure(IllegalStateException("Upload coordinator is not available."))
        val result = coordinator.prepareSend(
            session = mode.session,
            conversationId = conversationID,
            stagingDir = stagingDir,
            aspectWidth = aspectWidth,
            aspectHeight = aspectHeight,
        )
        result.onFailure { err ->
            val ex = err as? Exception
            if (ex != null && Mobile.isReauthRequired(ex)) {
                mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
            }
        }
        return result
    }

    fun cancelUpload(uploadId: String) {
        if (activeMode !is ActiveMode.Live) return
        scope.launch {
            uploadQueueCoordinator?.cancelUpload(uploadId)
        }
    }

    fun nudgePendingUploads() {
        val mode = activeMode as? ActiveMode.Live ?: return
        scope.launch {
            uploadQueueCoordinator?.nudgePendingUploads(mode.session)
        }
    }

    fun retryUpload(uploadId: String) {
        val mode = activeMode as? ActiveMode.Live ?: return
        scope.launch {
            val result = uploadQueueCoordinator?.retryUpload(mode.session, uploadId)
            result?.onFailure { err ->
                val ex = err as? Exception
                if (ex != null && Mobile.isReauthRequired(ex)) {
                    mode.onReauthRequired(mode.session.did, mode.session.keyAlias)
                } else {
                    syncError = err.message?.takeIf { it.isNotBlank() } ?: "Could not retry upload."
                }
            }
        }
    }

    suspend fun nextReminders(count: Int = 7): List<Long> = withContext(Dispatchers.IO) {
        val activeClient = client ?: return@withContext emptyList()
        val list = runCatching { activeClient.nextReminders(nowMs(), zone.id, count.toLong()) }
            .onFailure { Log.w(TAG, "nextReminders failed", it) }
            .getOrNull() ?: return@withContext emptyList()
        (0 until list.len().toInt()).map { list.get(it.toLong()) }
    }

    private suspend fun <T> onActiveClient(mode: ActiveMode, block: (WaffleClient) -> T): T? {
        return withContext(Dispatchers.IO) {
            mutex.withLock {
                if (activeMode !== mode) return@withLock null
                val cache = when (mode) {
                    is ActiveMode.Live -> client ?: return@withLock null
                    is ActiveMode.Demo -> {
                        val c = client ?: openDemoClient() ?: return@withLock null
                        client = c
                        if (!seedDemoIfNeeded(c, mode)) return@withLock null
                        c
                    }
                }
                block(cache)
            }
        }
    }

    private fun publish(loaded: Loaded?) {
        val mode = activeMode ?: return
        if (loaded == null) {
            loadState = if (today == null) LoadState.Failed else LoadState.Loaded
            return
        }
        if (loaded.key.mode !== mode || loaded.version <= appliedVersion) return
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

    private fun refreshDetails(ids: List<String>) {
        detailsJob?.cancel()
        detailsJob = scope.launch {
            ids.forEach { id -> readDetail(id)?.let { details[id] = it } }
            details.keys.retainAll(ids.toSet())
        }
    }

    private fun readViews(cache: WaffleClient, mode: ActiveMode, seenOnly: Boolean = false): Loaded {
        readVersion++
        if (!seenOnly) detailVersion = readVersion
        val currentZone = zone
        val key = ReadKey(mode, LocalDate.now(currentZone), currentZone.id)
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

    private fun openDemoClient(): WaffleClient? = runCatching {
        val dir = AccountScope.demoCacheDir(appContext.filesDir)
        dir.mkdirs()
        Mobile.openWaffleClient(dir.absolutePath)
    }.onFailure { Log.w(TAG, "could not open demo waffle cache", it) }.getOrNull()

    private fun seedDemoIfNeeded(client: WaffleClient, mode: ActiveMode.Demo): Boolean {
        val currentZone = zone
        val key = ReadKey(mode, LocalDate.now(currentZone), currentZone.id)
        if (demoSeededFor == key) return true
        return runCatching {
            client.loadSample(mode.did, preferences.handle, nowMs(), key.zoneId)
        }.onSuccess {
            demoSeededFor = key
            detailVersion = readVersion + 1
        }
            .onFailure { Log.w(TAG, "could not seed the demo data", it) }
            .isSuccess
    }

    private fun nowMs(): Long = System.currentTimeMillis()

    private fun CoreWaffle.toModel(client: WaffleClient): Waffle = Waffle(
        id = getID(),
        conversationId = getConversationID(),
        author = personOf(client, getAuthorDID()),
        createdAtMs = getCreatedAtMs(),
        durationMs = getDurationMs(),
        localPath = getLocalPath(),
        mediaKind = getMediaKind().ifBlank { Waffle.MEDIA_KIND_LOCAL },
        posterCid = getPosterCID(),
        aspectWidth = getAspectWidth(),
        aspectHeight = getAspectHeight(),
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
            timeZone = runCatching { ZoneId.of(getTimeZone()) }.getOrDefault(ZoneOffset.UTC),
            handle = handle.ifBlank { null },
        )
    }

    companion object {
        private const val TAG = "WaffleStore"
        const val DEMO_VIEWER_DID = "did:demo:robin"
    }
}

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

internal fun isKeyBackupNotFoundError(err: Throwable): Boolean {
    val message = (err.message ?: "").lowercase()
    val mentionsKeyBackup = message.contains("keybackup")
    val absent = message.contains("not found") ||
        message.contains("notfound") ||
        message.contains("recordnotfound") ||
        Regex("""\b404\b""").containsMatchIn(message)
    return mentionsKeyBackup && absent
}
