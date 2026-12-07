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
    fun homeShowsTheCoreVersion() {
        val version = Mobile.version()
        assertTrue("core version should not be empty", version.isNotEmpty())
        compose.onNode(hasText("Wednesday Waffle · core $version")).assertIsDisplayed()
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
