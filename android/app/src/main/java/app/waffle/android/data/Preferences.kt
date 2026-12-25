package app.waffle.android.data

import android.content.Context
import android.net.Uri
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import java.io.File
import java.io.FileOutputStream
import java.time.LocalTime
import java.time.ZoneId

// Preferences holds device settings (notifications, playback, time zone) plus
// per-account cached profile state. Profile keys are scoped by account DID so
// live accounts never inherit demo names ("Robin") or another account's data.
class Preferences(context: Context) {
    private val app = context.applicationContext
    private val prefs = app.getSharedPreferences(FILE_NAME, Context.MODE_PRIVATE)

    @Volatile
    private var accountDid: String? = null

    @Volatile
    private var demoMode: Boolean = false

    private fun profilePrefix(): String = when {
        demoMode -> "demo."
        !accountDid.isNullOrBlank() -> "acct.${AccountScope.accountKey(accountDid!!)}."
        else -> "signedout."
    }

    private fun defaultDisplayName(): String = if (demoMode) DEMO_DISPLAY_NAME else ""
    private fun defaultHandle(): String = if (demoMode) DEMO_HANDLE else ""

    /// Switches the active profile namespace to the given account DID (or demo
    /// mode) and reloads all profile Compose states from that namespace.
    fun setAccount(did: String?, demo: Boolean = false) {
        accountDid = did?.takeIf { it.isNotBlank() }
        demoMode = demo
        if (accountDid == null && !demo) {
            displayNameState.value = ""
            handleState.value = ""
            photoPathState.value = null
            blueskyImportDismissedState.value = false
            return
        }
        val prefix = profilePrefix()
        displayNameState.value = prefs.getString(prefix + KEY_DISPLAY_NAME, defaultDisplayName()) ?: defaultDisplayName()
        handleState.value = prefs.getString(prefix + KEY_HANDLE, defaultHandle()) ?: defaultHandle()
        photoPathState.value = prefs.getString(prefix + KEY_PHOTO_PATH, null)
        blueskyImportDismissedState.value = prefs.getBoolean(prefix + KEY_BLUESKY_DISMISSED, false)
    }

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
            if (accountDid != null || demoMode) {
                prefs.edit().putString(profilePrefix() + KEY_DISPLAY_NAME, value).apply()
            }
            displayNameState.value = value
        }
    private var displayNameState = mutableStateOf("")

    var handle: String
        get() = handleState.value
        set(value) {
            if (accountDid != null || demoMode) {
                prefs.edit().putString(profilePrefix() + KEY_HANDLE, value).apply()
            }
            handleState.value = value
        }
    private var handleState = mutableStateOf("")

    // photoPath is a file in this account's app storage, not the picker's URI.
    var photoPath: String?
        get() = photoPathState.value
        set(value) {
            if (accountDid != null || demoMode) {
                prefs.edit().putString(profilePrefix() + KEY_PHOTO_PATH, value).apply()
            }
            photoPathState.value = value
        }
    private var photoPathState = mutableStateOf<String?>(null)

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

    // Remembered per account so the "Use your Bluesky profile?" card is offered
    // once per account.
    var blueskyImportDismissed: Boolean
        get() = blueskyImportDismissedState.value
        set(value) {
            if (accountDid != null || demoMode) {
                prefs.edit().putBoolean(profilePrefix() + KEY_BLUESKY_DISMISSED, value).apply()
            }
            blueskyImportDismissedState.value = value
        }
    private var blueskyImportDismissedState = mutableStateOf(false)

    // importPhoto copies the picked image into this account's storage and
    // returns whether a usable file is now the profile photo. Call off main.
    fun importPhoto(uri: Uri): Boolean {
        val dir = AccountScope.profileDir(app.filesDir, accountDid).apply { mkdirs() }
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

    companion object {
        /// The settings file; WaffleApplication starts loading it at launch.
        const val FILE_NAME = "waffle.preferences"
        private const val KEY_REMINDER_ENABLED = "reminder.enabled"
        private const val KEY_REMINDER_MINUTES = "reminder.minutes"
        private const val KEY_NEW_WAFFLES = "newWaffles.enabled"
        private const val KEY_PAUSE_WHILE_TYPING = "playback.pauseWhileTyping"
        private const val KEY_DISPLAY_NAME = "profile.displayName"
        private const val KEY_HANDLE = "profile.handle"
        private const val KEY_PHOTO_PATH = "profile.photoPath"
        private const val KEY_AUTO_TIME_ZONE = "profile.autoTimeZone"
        private const val KEY_TIME_ZONE_ID = "profile.timeZoneId"
        private const val KEY_BLUESKY_DISMISSED = "profile.blueskyImportDismissed"
        private const val DEFAULT_REMINDER_MINUTES = 9 * 60
        private const val DEMO_DISPLAY_NAME = "Robin"
        private const val DEMO_HANDLE = "robin.bsky.social"
    }
}
