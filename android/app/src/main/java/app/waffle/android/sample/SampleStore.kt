package app.waffle.android.sample

import androidx.compose.runtime.mutableStateListOf
import java.time.DayOfWeek
import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.time.LocalTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.TextStyle
import java.time.temporal.ChronoUnit
import java.util.Locale
import java.util.UUID

// TEMPORARY. This file is the whole of round 1a's data model: the demo people,
// the demo conversations, the demo waffles, and the rules for "new", "your
// turn", rounds and quiet days, all seeded from the real clock so the app opens
// on a day something is due (design/ui-build.md).
//
// Every rule below belongs in the core, which is the single implementation of
// data rules (AGENTS.md). When the core grows a feed/conversation API this file
// goes away: nothing here reads or writes a record or a blob, it is sample data
// and display logic only.

data class Person(
    val id: String,
    val name: String,
    val timeZone: ZoneId,
    val handle: String? = null,
    val photoPath: String? = null,
)

data class Conversation(
    val id: String,
    val title: String,
    val kind: Kind,
    /// Everyone but me, in the order the sketches list them.
    val members: List<Person>,
    /// Weekdays a waffle is due, in my time zone.
    val days: Set<DayOfWeek>,
    /// Ages the friendship line on Friends; the real field arrives with the
    /// conversation record.
    val since: Instant,
) {
    enum class Kind { Direct, Group }
}

data class Waffle(
    val id: String,
    val author: Person,
    val conversationId: String,
    val recordedAt: Instant,
    val duration: Duration,
    /// An asset name ("anna.mp4") for a bundled demo clip, or a URI string for
    /// something recorded on this device.
    val source: String,
    val seen: Boolean = false,
)

/// One round of a conversation: the waffles everyone sent on the same due day.
data class Round(
    val day: LocalDate,
    val label: String,
    val waffles: List<Waffle>,
)

data class NextDue(val day: DayOfWeek, val conversations: List<Conversation>)

class SampleStore(private val preferences: Preferences) {
    private val rows = mutableStateListOf<Waffle>()

    val conversations: List<Conversation>
    val me: Person
        get() = Person(
            id = ME_ID,
            name = preferences.displayName,
            timeZone = preferences.timeZone,
            handle = preferences.handle,
            photoPath = preferences.photoPath,
        )

    private val zone: ZoneId get() = preferences.timeZone

    init {
        val weekday = today.dayOfWeek
        conversations = listOf(
            Conversation(
                id = ANNA_ID,
                title = "Anna",
                kind = Conversation.Kind.Direct,
                members = listOf(
                    Person("anna", "Anna", ZoneId.of("Asia/Hong_Kong"), "anna.bsky.social"),
                ),
                days = setOf(weekday),
                since = weeksAgo(48),
            ),
            Conversation(
                id = CLIMBING_ID,
                title = "Climbing crew",
                kind = Conversation.Kind.Group,
                members = listOf(
                    Person("leo", "Leo", ZoneId.of("Europe/London"), "leo.bsky.social"),
                    Person("sam", "Sam", ZoneId.of("Europe/London"), "sam.bsky.social"),
                    Person("kat", "Kat", ZoneId.of("Europe/London"), "kat.bsky.social"),
                    Person("jo", "Jo", ZoneId.of("Europe/Berlin"), "jo.bsky.social"),
                ),
                days = setOf(weekday),
                since = weeksAgo(7),
            ),
            Conversation(
                id = MIA_ID,
                title = "Mia",
                kind = Conversation.Kind.Direct,
                members = listOf(
                    Person("mia", "Mia", ZoneId.of("Europe/Lisbon"), "mia.bsky.social"),
                ),
                days = miaDays(weekday),
                since = weeksAgo(12),
            ),
            Conversation(
                id = PARENTS_ID,
                title = "Mum & Dad",
                kind = Conversation.Kind.Group,
                members = listOf(
                    Person("mum", "Mum", ZoneId.of("Europe/London")),
                    Person("dad", "Dad", ZoneId.of("Europe/London")),
                ),
                days = setOf(weekday),
                since = weeksAgo(30),
            ),
        )
        seed()
    }

    // MARK: - Rules

    val today: LocalDate get() = LocalDate.now(zone)

    fun isDueToday(conversation: Conversation): Boolean = today.dayOfWeek in conversation.days

    /// Newest first: everything other people sent in this round that I have not
    /// watched yet.
    val newWaffles: List<Waffle>
        get() = rows
            .filter { it.author.id != ME_ID && !it.seen }
            .filter { waffle -> conversation(waffle.conversationId)?.let { inRound(it, waffle) } == true }
            .sortedByDescending { it.recordedAt }

    /// Conversations due today that have no waffle from me in the current round.
    val yourTurn: List<Conversation>
        get() = conversations.filter { isDueToday(it) && roundOf(it).none { w -> w.author.id == ME_ID } }

    val isQuietDay: Boolean get() = newWaffles.isEmpty() && yourTurn.isEmpty()

    /// The next weekday something is due, and who will be due then.
    val nextDue: NextDue?
        get() {
            val from = today
            for (ahead in 1L..7L) {
                val day = from.plusDays(ahead)
                val due = conversations.filter { day.dayOfWeek in it.days }
                if (due.isNotEmpty()) return NextDue(day.dayOfWeek, due)
            }
            return null
        }

    /// Every round of a conversation, newest first, including the current one
    /// even when nobody has sent in it yet.
    fun rounds(conversation: Conversation): List<Round> {
        val current = currentRoundStart(conversation)
        val byStart = rows
            .filter { it.conversationId == conversation.id }
            .groupBy { roundStartOnOrBefore(it.recordedAt.atZone(zone).toLocalDate(), conversation.days) }
        return (byStart.keys + current)
            .distinct()
            .sortedDescending()
            .map { start ->
                Round(
                    day = start.atZone(zone).toLocalDate(),
                    label = if (start == current) "This week" else formatDate(start.atZone(zone).toLocalDate()),
                    waffles = byStart[start].orEmpty().sortedBy { it.recordedAt },
                )
            }
    }

    /// The line under a name on Today: how far into this round the conversation
    /// is, plus the peer's local time when it differs from mine.
    fun subtitle(conversation: Conversation): String = when (conversation.kind) {
        Conversation.Kind.Direct -> {
            val peer = conversation.members.first()
            val sent = roundOf(conversation).any { it.author.id == peer.id }
            val base = if (sent) "Already sent" else "Nobody yet today"
            localTimeText(peer)?.let { "$base · $it" } ?: base
        }
        Conversation.Kind.Group -> {
            val participants = conversation.members.map { it.id }.toSet() + ME_ID
            val inCount = roundOf(conversation).map { it.author.id }.distinct().count { it in participants }
            "$inCount of ${conversation.members.size + 1} in"
        }
    }

    /// "5:41 pm there", or null when that person is in my own time zone: local
    /// times are only ever shown when they differ from mine.
    fun localTimeText(person: Person): String? {
        if (person.timeZone == zone) return null
        return "${clockText(person.timeZone)} there"
    }

    /// "8:10 am their time" for the player's header: when the sender recorded,
    /// read in their own zone. Null when they keep my clock, because then the
    /// number would only repeat what my phone already says.
    fun recordedTimeText(waffle: Waffle): String? {
        if (waffle.author.timeZone == zone) return null
        val local = waffle.recordedAt.atZone(waffle.author.timeZone).toLocalTime()
        return "${formatTime(local)} their time"
    }

    /// "5:41 pm in Hong Kong" for a conversation header, or null in my own zone.
    fun localTimeInPlace(person: Person): String? {
        if (person.timeZone == zone) return null
        val place = person.timeZone.id.substringAfterLast('/').replace('_', ' ')
        return "${clockText(person.timeZone)} in $place"
    }

    /// "Wednesdays" or "Wed & Sun".
    fun daysText(conversation: Conversation): String {
        val days = conversation.days.sorted()
        if (days.size == 1) {
            return days.first().getDisplayName(TextStyle.FULL, Locale.getDefault()) + "s"
        }
        return days.joinToString(" & ") { it.getDisplayName(TextStyle.SHORT, Locale.getDefault()) }
    }

    /// "Every Wednesday" or "Wed & Sun" for a conversation header.
    fun scheduleText(conversation: Conversation): String {
        val days = conversation.days.sorted()
        if (days.size == 1) {
            return "Every " + days.first().getDisplayName(TextStyle.FULL, Locale.getDefault())
        }
        return days.joinToString(" & ") { it.getDisplayName(TextStyle.SHORT, Locale.getDefault()) }
    }

    /// "Wednesdays · 48 weeks" or "Wednesdays · 5 people".
    fun friendSubtitle(conversation: Conversation): String {
        val detail = if (conversation.kind == Conversation.Kind.Direct) {
            "${weeksOf(conversation)} weeks"
        } else {
            "${conversation.members.size + 1} people"
        }
        return "${daysText(conversation)} · $detail"
    }

    /// Everyone in the conversation, me last.
    fun participants(conversation: Conversation): List<Person> = conversation.members + me

    // MARK: - Mutations

    fun conversation(id: String): Conversation? = conversations.firstOrNull { it.id == id }

    fun waffle(id: String): Waffle? = rows.firstOrNull { it.id == id }

    fun waffles(ids: Collection<String>): List<Waffle> {
        val wanted = ids.toSet()
        return rows.filter { it.id in wanted }.sortedBy { it.recordedAt }
    }

    /// The waffles a conversation's New thumbnail opens: this round's unseen ones,
    /// oldest first so they play in the order they arrived.
    fun unseenIn(conversationId: String): List<Waffle> {
        val conversation = conversation(conversationId) ?: return emptyList()
        return roundOf(conversation)
            .filter { it.author.id != ME_ID && !it.seen }
            .sortedBy { it.recordedAt }
    }

    /// The most recent waffles of any conversation, for a quiet day's rewatch row.
    fun recent(count: Int): List<Waffle> = rows.sortedByDescending { it.recordedAt }.take(count)

    /// The conversation's newest waffle, for the thin thumbnail on Friends.
    fun latest(conversationId: String): Waffle? =
        rows.filter { it.conversationId == conversationId }.maxByOrNull { it.recordedAt }

    /// Marks waffles watched. The player calls this per waffle, as each one ends
    /// or as the viewer moves past it (design/ui-build.md).
    fun markSeen(ids: Collection<String>) {
        if (ids.isEmpty()) return
        val wanted = ids.toSet()
        for (index in rows.indices) {
            val waffle = rows[index]
            if (!waffle.seen && waffle.id in wanted) rows[index] = waffle.copy(seen = true)
        }
    }

    /// Adds a waffle I just recorded, which takes the conversation out of Your
    /// turn straight away.
    fun addMyWaffle(
        conversationId: String,
        source: String,
        duration: Duration = clipDurations[source] ?: Duration.ZERO,
    ) {
        check(conversation(conversationId) != null) { "no conversation $conversationId" }
        rows += Waffle(
            id = "mine-${UUID.randomUUID()}",
            author = me,
            conversationId = conversationId,
            recordedAt = Instant.now(),
            duration = duration,
            source = source,
            seen = true,
        )
    }

    // MARK: - Round arithmetic

    // Instant only goes as far as days, so weeks are days divided by seven.
    private fun weeksOf(conversation: Conversation): Int =
        (Duration.between(conversation.since, Instant.now()).toDays() / 7).toInt().coerceAtLeast(1)

    /// The start of the most recent due day on or before today.
    fun currentRoundStart(conversation: Conversation): Instant =
        roundStartOnOrBefore(today, conversation.days)

    private fun roundOf(conversation: Conversation): List<Waffle> {
        val start = currentRoundStart(conversation)
        return rows.filter {
            it.conversationId == conversation.id && !it.recordedAt.isBefore(start)
        }
    }

    private fun inRound(conversation: Conversation, waffle: Waffle): Boolean =
        !waffle.recordedAt.isBefore(currentRoundStart(conversation))

    private fun roundStartOnOrBefore(day: LocalDate, days: Set<DayOfWeek>): Instant {
        var cursor = day
        repeat(7) {
            if (cursor.dayOfWeek in days) return cursor.atStartOfDay(zone).toInstant()
            cursor = cursor.minusDays(1)
        }
        // No due day at all is a broken conversation; fall back to today so the
        // arithmetic below still has a start.
        return day.atStartOfDay(zone).toInstant()
    }

    private fun previousDueDays(conversation: Conversation, count: Int): List<LocalDate> {
        val out = mutableListOf<LocalDate>()
        var cursor = currentRoundStart(conversation).atZone(zone).toLocalDate().minusDays(1)
        while (out.size < count) {
            if (cursor.dayOfWeek in conversation.days) out += cursor
            cursor = cursor.minusDays(1)
        }
        return out
    }

    // MARK: - Seeding

    private fun weeksAgo(weeks: Long): Instant = Instant.now().minus(Duration.ofDays(weeks * 7))

    private fun miaDays(weekday: DayOfWeek): Set<DayOfWeek> =
        if (weekday == DayOfWeek.SUNDAY) {
            setOf(weekday, DayOfWeek.WEDNESDAY)
        } else {
            setOf(weekday, DayOfWeek.SUNDAY)
        }

    private var clipCursor = 0

    private fun nextClip(): String = CLIPS[clipCursor++ % CLIPS.size]

    private fun seed() {
        // Three earlier rounds per conversation, where everyone sent, then the
        // current round from the brief (design/ui-build.md).
        conversations.forEach { seedEarlierRounds(it) }

        // Anna: her 08:10 in Hong Kong, which is 00:10 where I am, so it always
        // lands in this round. Not seen, and I have not sent.
        val anna = conversation(ANNA_ID)!!
        val annaPeer = anna.members.first()
        add(annaPeer, anna, inRound(anna, timeIn(annaPeer.timeZone, 8, 10)))

        // Climbing crew: Leo two hours ago (unseen), Sam five hours ago (seen).
        val climbing = conversation(CLIMBING_ID)!!
        add(climbing.members[0], climbing, inRound(climbing, Instant.now().minus(2, ChronoUnit.HOURS)))
        add(
            climbing.members[1], climbing,
            inRound(climbing, Instant.now().minus(5, ChronoUnit.HOURS)),
            seen = true,
        )

        // Mia: nobody has sent yet this round.

        // Mum & Dad: I sent at 08:02 and Mum sent, so it is done.
        val parents = conversation(PARENTS_ID)!!
        add(me, parents, inRound(parents, timeIn(zone, 8, 2)))
        add(parents.members.first(), parents, inRound(parents, timeIn(zone, 9, 30)), seen = true)
    }

    private fun seedEarlierRounds(conversation: Conversation) {
        val participants = conversation.members + me
        for (day in previousDueDays(conversation, 3)) {
            participants.forEachIndexed { index, person ->
                val at = day.atTime(9, 0).plusMinutes(index * 7L).atZone(zone).toInstant()
                add(person, conversation, at, seen = true)
            }
        }
    }

    private fun timeIn(zone: ZoneId, hour: Int, minute: Int): Instant {
        val now = Instant.now()
        var at = LocalDate.now(zone).atTime(hour, minute).atZone(zone).toInstant()
        if (at.isAfter(now)) at = at.minus(1, ChronoUnit.DAYS)
        return at
    }

    // inRound keeps a sealed instant inside the current round and inside the past:
    // the demo must never open with the seeding it depends on pushed into last
    // week, or stamped in the future after a round boundary.
    private fun inRound(conversation: Conversation, time: Instant): Instant =
        time.coerceAtLeast(currentRoundStart(conversation)).coerceAtMost(Instant.now())

    private fun add(
        author: Person,
        conversation: Conversation,
        at: Instant,
        seen: Boolean = false,
    ) {
        val source = if (author.id == ME_ID) MY_CLIP else nextClip()
        rows += Waffle(
            id = "${conversation.id}-${author.id}-${at.epochSecond}",
            author = author,
            conversationId = conversation.id,
            recordedAt = at,
            duration = clipDurations[source] ?: Duration.ZERO,
            source = source,
            seen = seen,
        )
    }

    companion object {
        const val ME_ID = "me"

        private const val ANNA_ID = "anna"
        private const val CLIMBING_ID = "climbing"
        private const val MIA_ID = "mia"
        private const val PARENTS_ID = "parents"

        /// The clip the pretend-send button in the round 1a record placeholder
        /// attaches: the brief gives my own seed waffles the same one.
        const val MY_CLIP = "mum.mp4"

        private val CLIPS = listOf("anna.mp4", "leo.mp4", "mia.mp4", "mum.mp4")

        /// Measured from fixtures/videos/demo so a thumbnail badge and the
        /// player's length agree with the real clip.
        private val clipDurations = mapOf(
            "anna.mp4" to Duration.ofSeconds(8),
            "leo.mp4" to Duration.ofSeconds(11),
            "mia.mp4" to Duration.ofSeconds(7),
            "mum.mp4" to Duration.ofSeconds(9),
        )
    }
}

/// "10 December". The formatter is built per call so a locale change is picked
/// up without a restart.
fun formatDate(day: LocalDate): String =
    day.format(DateTimeFormatter.ofPattern("d MMMM", Locale.getDefault()))

fun formatWeekday(day: LocalDate): String =
    day.dayOfWeek.getDisplayName(TextStyle.FULL, Locale.getDefault())

fun formatWeekday(day: DayOfWeek): String = day.getDisplayName(TextStyle.FULL, Locale.getDefault())

/// "0:48" for a waffle's length.
fun formatDuration(duration: Duration): String {
    val seconds = duration.seconds
    return "%d:%02d".format(seconds / 60, seconds % 60)
}

/// "9:00 am": 12-hour clock, lowercase, exactly as the sketches print it.
fun formatTime(time: LocalTime): String {
    val hour = when (val h = time.hour % 12) {
        0 -> 12
        else -> h
    }
    val suffix = if (time.hour < 12) "am" else "pm"
    return "$hour:${time.minute.toString().padStart(2, '0')} $suffix"
}

private fun clockText(zone: ZoneId): String = formatTime(LocalTime.now(zone))
