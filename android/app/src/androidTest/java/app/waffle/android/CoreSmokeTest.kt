package app.waffle.android

import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.junit4.v2.createAndroidComposeRule
import androidx.test.ext.junit.runners.AndroidJUnit4
import app.waffle.core.mobile.Mobile
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith

// CoreSmokeTest runs on a device because the gomobile library only loads in an
// Android process, so the JVM unit tests can never cover it.
@RunWith(AndroidJUnit4::class)
class CoreSmokeTest {
    @get:Rule
    val compose = createAndroidComposeRule<MainActivity>()

    @Test
    fun signedOutLaunchShowsTheSignInScreen() {
        val version = Mobile.version()
        assertTrue("core version should not be empty", version.isNotEmpty())
        val tagline = hasText("A short video for each friend, once a week.")
        // The activity loads the stored session off the main thread before it
        // knows whether to show sign-in, so wait for that to settle.
        compose.waitUntil(5_000) {
            compose.onAllNodes(tagline).fetchSemanticsNodes().isNotEmpty()
        }
        compose.onNode(tagline).assertIsDisplayed()
        compose.onNode(hasText("Sign in")).assertIsDisplayed()
    }

    @Test
    fun coreHashesRawContent() {
        // The same input the Go test hashes, so a binding mix-up shows up here.
        assertEquals(
            "bafkreic7vnpuhufs7f2snz62vsy6il75c6hcaz6ftiadnugzqsr35quj7m",
            Mobile.cidForRaw("waffle".toByteArray()),
        )
    }
}
