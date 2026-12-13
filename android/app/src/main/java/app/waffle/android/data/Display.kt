package app.waffle.android.data

import java.time.DayOfWeek
import java.time.Duration
import java.time.Instant
import java.time.LocalDate
import java.time.LocalTime
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.TextStyle
import java.util.Locale

// Presentation only: the dates, clocks, durations and the wording the sketches
// show, all built from fields the core returns. No rule lives here (AGENTS.md):
// what is new, whose turn it is and which day is due are the core's.

/// "10 December". Every round label calls this, so the formatter is built once
/// per locale rather than per call; a locale change still builds a new one.
fun formatDate(day: LocalDate): String = dateFormatter().format(day)

@Volatile
private var cachedDateFormatter: Pair<Locale, DateTimeFormatter>? = null

private fun dateFormatter(): DateTimeFormatter {
    val locale = Locale.getDefault()
    cachedDateFormatter?.let { (cachedLocale, formatter) -> if (cachedLocale == locale) return formatter }
    return DateTimeFormatter.ofPattern("d MMMM", locale).also { cachedDateFormatter = locale to it }
}

fun formatWeekday(day: LocalDate): String =
    day.dayOfWeek.getDisplayName(TextStyle.FULL, Locale.getDefault())

fun formatWeekday(day: DayOfWeek): String =
    day.getDisplayName(TextStyle.FULL, Locale.getDefault())

/// "0:48" for a waffle's length.
fun formatDuration(duration: Duration): String {
    val seconds = duration.seconds
    return "%d:%02d".format(seconds / 60, seconds % 60)
}

fun formatDuration(millis: Long): String = formatDuration(Duration.ofMillis(millis))

/// "9:00 am": 12-hour clock, lowercase, exactly as the sketches print it.
fun formatTime(time: LocalTime): String {
    val hour = when (val h = time.hour % 12) {
        0 -> 12
        else -> h
    }
    val suffix = if (time.hour < 12) "am" else "pm"
    return "$hour:${time.minute.toString().padStart(2, '0')} $suffix"
}

/// The wall clock in zone right now.
fun clockText(zone: ZoneId): String = formatTime(LocalTime.now(zone))

/// The line under a name on Today: how far into this round the conversation is,
/// plus the peer's local time when it differs from mine.
fun turnSubtitle(turn: Turn, myZone: ZoneId): String = when (turn.conversation.kind) {
    Conversation.Kind.Direct -> {
        val base = if (turn.peerSent) "Already sent" else "Nobody yet today"
        turn.conversation.members.firstOrNull()
            ?.let { localTimeThere(it, myZone) }
            ?.let { "$base · $it" }
            ?: base
    }
    Conversation.Kind.Group -> "${turn.sentCount} of ${turn.total} in"
}

/// "5:41 pm there", or null when that person keeps my clock: local times are
/// only ever shown when they differ from mine.
fun localTimeThere(person: Person, myZone: ZoneId): String? {
    if (person.timeZone == myZone) return null
    return "${clockText(person.timeZone)} there"
}

/// "5:41 pm in Hong Kong", or null when the person keeps my clock.
fun localTimeInPlace(person: Person, myZone: ZoneId): String? {
    if (person.timeZone == myZone) return null
    val place = person.timeZone.id.substringAfterLast('/').replace('_', ' ')
    return "${clockText(person.timeZone)} in $place"
}

/// "8:10 am their time" for the player's header: when the sender recorded, read
/// in their own zone. Null when they keep my clock, because the number would
/// only repeat what my phone already says.
fun recordedTimeText(waffle: Waffle, myZone: ZoneId): String? {
    if (waffle.author.timeZone == myZone) return null
    val local = Instant.ofEpochMilli(waffle.createdAtMs).atZone(waffle.author.timeZone).toLocalTime()
    return "${formatTime(local)} their time"
}

/// "Wednesdays" or "Wed & Sun", from the core's day mask.
fun daysText(conversation: Conversation): String {
    val days = scheduleDays(conversation.daysMask)
    if (days.size == 1) {
        return days.first().getDisplayName(TextStyle.FULL, Locale.getDefault()) + "s"
    }
    return days.joinToString(" & ") { it.getDisplayName(TextStyle.SHORT, Locale.getDefault()) }
}

/// "Every Wednesday" or "Wed & Sun" for a conversation header.
fun scheduleText(conversation: Conversation): String {
    val days = scheduleDays(conversation.daysMask)
    if (days.size == 1) {
        return "Every " + days.first().getDisplayName(TextStyle.FULL, Locale.getDefault())
    }
    return days.joinToString(" & ") { it.getDisplayName(TextStyle.SHORT, Locale.getDefault()) }
}

/// "Wednesdays · 48 weeks" or "Wed & Sun · 5 people".
fun friendSubtitle(conversation: Conversation): String {
    val detail = if (conversation.kind == Conversation.Kind.Direct) {
        "${weeksSince(conversation.sinceMs)} weeks"
    } else {
        "${conversation.members.size + 1} people"
    }
    return "${daysText(conversation)} · $detail"
}

/// The quiet day's line: when the next waffles are due and who is in them.
fun nextDueText(today: TodayData, myZone: ZoneId): String {
    val titles = today.nextDue.map { it.title }
    if (titles.isEmpty()) return "No check-ins are scheduled yet."
    val day = Instant.ofEpochMilli(today.nextDueMs).atZone(myZone).toLocalDate()
    return "Next check-in on ${formatWeekday(day)}\nwith ${andList(titles)}."
}

/// Everyone in the conversation, me last.
fun participants(conversation: Conversation, me: Person): List<Person> = conversation.members + me

// The core's mask is bit 0 Sunday through bit 6 Saturday; the screens list a
// week Monday first, as the sketches do.
private fun scheduleDays(mask: Long): List<DayOfWeek> =
    (0L..6L)
        .filter { (mask shr it.toInt()) and 1L == 1L }
        .map { bit -> if (bit == 0L) DayOfWeek.SUNDAY else DayOfWeek.of(bit.toInt()) }
        .sorted()

private fun weeksSince(sinceMs: Long): Int =
    ((System.currentTimeMillis() - sinceMs) / Duration.ofDays(7).toMillis()).toInt().coerceAtLeast(1)

private fun andList(items: List<String>): String = when (items.size) {
    0 -> ""
    1 -> items.first()
    else -> items.dropLast(1).joinToString(", ") + " and " + items.last()
}
