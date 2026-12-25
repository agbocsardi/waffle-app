package app.waffle.android.ui.settings

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class ProfileSaveStateTest {
    @Test
    fun successfulBlueskyFallbackImportEnablesSaveEvenWhenProfileFetchFailed() {
        assertTrue(
            profileSaveEnabled(
                profileLoaded = false,
                avatarRemoved = false,
                localAvatarReplaced = false,
                blueskyImported = true,
                displayName = "Alice",
                loading = false,
                saving = false,
            ),
        )
    }

    @Test
    fun saveStaysDisabledUntilProfileOrAvatarOrImportIntentExists() {
        assertFalse(
            profileSaveEnabled(
                profileLoaded = false,
                avatarRemoved = false,
                localAvatarReplaced = false,
                blueskyImported = false,
                displayName = "Alice",
                loading = false,
                saving = false,
            ),
        )
        assertFalse(
            profileSaveEnabled(
                profileLoaded = true,
                avatarRemoved = false,
                localAvatarReplaced = false,
                blueskyImported = false,
                displayName = "   ",
                loading = false,
                saving = false,
            ),
        )
        assertFalse(
            profileSaveEnabled(
                profileLoaded = true,
                avatarRemoved = false,
                localAvatarReplaced = false,
                blueskyImported = true,
                displayName = "Alice",
                loading = true,
                saving = false,
            ),
        )
    }
}
