package app.waffle.android.sample

import android.content.Context
import android.net.Uri
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import java.io.File
import java.io.FileOutputStream
import java.time.LocalTime
import java.time.ZoneId

// Preferences is the only state that survives a restart in round 1a: the
// notification switches, the playback switch and the profile. Everything else
// is sample data (SampleStore.kt) and in memory until the core owns it.
//
// Each property mirrors a SharedPreferences value in a Compose state so screens
// recompose on a change; SharedPreferences itself has no observable read.
class Preferences(context: Context) {
    private val app = context.applicationContext
    private val prefs = app.getSharedPreferences("waffle.preferences", Context.MODE_PRIVATE)

    var reminderEnabled: Boolean
        get() = reminderEnabledState.value
        set(value) {
            prefs.edit().putBoolean(KEY_REMINDER_ENABLED, value).apply()
            reminderEnabledState.value = value
        }
    private var reminderEnabledState = mutableStateOf(prefs.getBoolean(KEY_REMINDER_ENABLED, true))

    // reminderMinutes is minutes after local midnight, the unit the Material 3
    // time picker works in.
    var reminderMinutes: Int
        get() = reminderMinutesState.value
        set(value) {
            prefs.edit().putInt(KEY_REMINDER_MINUTES, value).apply()
            reminderMinutesState.value = value
        }
    private var reminderMinutesState =
        mutableStateOf(prefs.getInt(KEY_REMINDER_MINUTES, DEFAULT_REMINDER_MINUTES))

    val reminderTime: LocalTime get() = LocalTime.of(reminderMinutes / 60, reminderMinutes % 60)

    // Stored only in round 1a: nothing in the app sends notifications yet.
    var newWafflesEnabled: Boolean
        get() = newWafflesEnabledState.value
        set(value) {
            prefs.edit().putBoolean(KEY_NEW_WAFFLES, value).apply()
            newWafflesEnabledState.value = value
        }
    private var newWafflesEnabledState = mutableStateOf(prefs.getBoolean(KEY_NEW_WAFFLES, true))

    // Pause while I type defaults off: watching keeps playing unless asked
    // otherwise (design/README.md).
    var pauseWhileTyping: Boolean
        get() = pauseWhileTypingState.value
        set(value) {
            prefs.edit().putBoolean(KEY_PAUSE_WHILE_TYPING, value).apply()
            pauseWhileTypingState.value = value
        }
    private var pauseWhileTypingState =
        mutableStateOf(prefs.getBoolean(KEY_PAUSE_WHILE_TYPING, false))

    var displayName: String
        get() = displayNameState.value
        set(value) {
            prefs.edit().putString(KEY_DISPLAY_NAME, value).apply()
            displayNameState.value = value
        }
    private var displayNameState = mutableStateOf(prefs.getString(KEY_DISPLAY_NAME, "Robin")!!)

    // The handle is read-only in the profile. The session record the core stores
    // carries a DID and no handle, so round 1a keeps the sample one here; the
    // profile record will own it once the core exposes it.
    var handle: String
        get() = handleState.value
        set(value) {
            prefs.edit().putString(KEY_HANDLE, value).apply()
            handleState.value = value
        }
    private var handleState = mutableStateOf(prefs.getString(KEY_HANDLE, "robin.bsky.social")!!)

    // photoPath is a file in this app's storage, not the picker's URI: the picker
    // grant dies with the process, and a copy is never re-readable afterwards.
    var photoPath: String?
        get() = photoPathState.value
        set(value) {
            prefs.edit().putString(KEY_PHOTO_PATH, value).apply()
            photoPathState.value = value
        }
    private var photoPathState = mutableStateOf(prefs.getString(KEY_PHOTO_PATH, null))

    var autoTimeZone: Boolean
        get() = autoTimeZoneState.value
        set(value) {
            prefs.edit().putBoolean(KEY_AUTO_TIME_ZONE, value).apply()
            autoTimeZoneState.value = value
        }
    private var autoTimeZoneState = mutableStateOf(prefs.getBoolean(KEY_AUTO_TIME_ZONE, true))

    var timeZoneId: String
        get() = timeZoneIdState.value
        set(value) {
            prefs.edit().putString(KEY_TIME_ZONE_ID, value).apply()
            timeZoneIdState.value = value
        }
    private var timeZoneIdState =
        mutableStateOf(prefs.getString(KEY_TIME_ZONE_ID, ZoneId.systemDefault().id)!!)

    // The profile's time zone, and so the one every conversation rule is read
    // in: the device's while the switch is on.
    val timeZone: ZoneId
        get() = if (autoTimeZone) {
            ZoneId.systemDefault()
        } else {
            runCatching { ZoneId.of(timeZoneId) }.getOrDefault(ZoneId.systemDefault())
        }

    // Remembered so the "Use your Bluesky profile?" card is offered once.
    var blueskyImportDismissed: Boolean
        get() = blueskyImportDismissedState.value
        set(value) {
            prefs.edit().putBoolean(KEY_BLUESKY_DISMISSED, value).apply()
            blueskyImportDismissedState.value = value
        }
    private var blueskyImportDismissedState =
        mutableStateOf(prefs.getBoolean(KEY_BLUESKY_DISMISSED, false))

    // importPhoto copies the picked image into app storage and returns whether a
    // usable file is now the profile photo. It reads and writes files, so call it
    // off the main thread.
    fun importPhoto(uri: Uri): Boolean {
        val dir = File(app.filesDir, "profile").apply { mkdirs() }
        // A new name per import, so the avatar cache (keyed by path) and
        // anything remembering the old path see the change.
        val target = File(dir, "photo-${System.currentTimeMillis()}.jpg")
        val tmp = File(dir, "${target.name}.tmp")
        val previous = photoPath
        return try {
            val input = app.contentResolver.openInputStream(uri) ?: return false
            input.use { stream ->
                FileOutputStream(tmp).use { out -> stream.copyTo(out) }
            }
            if (!tmp.renameTo(target)) {
                target.delete()
                if (!tmp.renameTo(target)) {
                    tmp.delete()
                    return false
                }
            }
            photoPath = target.absolutePath
            previous?.takeIf { it != target.absolutePath }?.let { File(it).delete() }
            true
        } catch (e: Exception) {
            tmp.delete()
            false
        }
    }

    private companion object {
        const val KEY_REMINDER_ENABLED = "reminder.enabled"
        const val KEY_REMINDER_MINUTES = "reminder.minutes"
        const val KEY_NEW_WAFFLES = "newWaffles.enabled"
        const val KEY_PAUSE_WHILE_TYPING = "playback.pauseWhileTyping"
        const val KEY_DISPLAY_NAME = "profile.displayName"
        const val KEY_HANDLE = "profile.handle"
        const val KEY_PHOTO_PATH = "profile.photoPath"
        const val KEY_AUTO_TIME_ZONE = "profile.autoTimeZone"
        const val KEY_TIME_ZONE_ID = "profile.timeZoneId"
        const val KEY_BLUESKY_DISMISSED = "profile.blueskyImportDismissed"
        const val DEFAULT_REMINDER_MINUTES = 9 * 60
    }
}
