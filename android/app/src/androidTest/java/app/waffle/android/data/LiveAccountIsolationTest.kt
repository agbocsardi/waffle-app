package app.waffle.android.data

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class LiveAccountIsolationTest {
    private val app = ApplicationProvider.getApplicationContext<Application>()
    private val didA = "did:plc:isolationtestaccountaaaaaa"
    private val didB = "did:plc:isolationtestaccountbbbbbb"

    @Test
    fun livePreferencesNeverSeedDemoDefaultsOrLeakAcrossAccounts() {
        val prefs = Preferences(app)

        prefs.setAccount(didA, demo = false)
        assertEquals("", prefs.displayName)
        assertEquals("", prefs.handle)
        assertFalse(prefs.blueskyImportDismissed)

        prefs.displayName = "Alice"
        prefs.handle = "alice.example"
        prefs.blueskyImportDismissed = true

        // Switching to account B must not leak Alice's state or demo defaults.
        prefs.setAccount(didB, demo = false)
        assertEquals("", prefs.displayName)
        assertEquals("", prefs.handle)
        assertFalse(prefs.blueskyImportDismissed)

        // Explicit demo mode keeps demo defaults isolated.
        prefs.setAccount(WaffleStore.DEMO_VIEWER_DID, demo = true)
        assertEquals("Robin", prefs.displayName)
        assertEquals("robin.bsky.social", prefs.handle)

        // Signing out clears in-memory profile fields.
        prefs.setAccount(null, demo = false)
        assertEquals("", prefs.displayName)
        assertEquals("", prefs.handle)
        assertNull(prefs.photoPath)

        // Returning to account A restores Alice's profile.
        prefs.setAccount(didA, demo = false)
        assertEquals("Alice", prefs.displayName)
        assertEquals("alice.example", prefs.handle)
        assertTrue(prefs.blueskyImportDismissed)
    }
}
