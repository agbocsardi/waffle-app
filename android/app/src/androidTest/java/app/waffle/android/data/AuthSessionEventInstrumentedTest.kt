package app.waffle.android.data

import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.AuthViewModel
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.auth.SessionRecord
import app.waffle.android.auth.SessionStore
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

// Proves a sign-out/reauth event emitted from a background path (signOutIfMatching)
// is observed by the app-level AuthViewModel and moves the UI state to signed out.
@RunWith(AndroidJUnit4::class)
class AuthSessionEventInstrumentedTest {
    @Test
    fun invalidationEventTransitionsAuthViewModelToSignedOut() {
        val app = ApplicationProvider.getApplicationContext<WaffleApplication>()
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        val signer = KeystoreSigner.create()
        val did = "did:plc:abcdefghijklmnopqrstuvwx"
        val session = SessionRecord(
            did = did,
            pdsUrl = "https://pds.example.com",
            issuer = "https://auth.example.com",
            clientId = "https://waffle.app/client.json",
            scope = "atproto transition:generic",
            accessToken = "access-1",
            refreshToken = "refresh-1",
            expiresAtUnix = System.currentTimeMillis() / 1000 + 3600,
            dpoPNonce = "",
            keyAlias = signer.alias,
        )
        runBlocking {
            app.sessionCoordinatorHolder.closeAll()
            app.authRepository.signOut()
        }
        SessionStore(app.filesDir).saveSession(session)
        var viewModel: AuthViewModel? = null
        instrumentation.runOnMainSync {
            viewModel = AuthViewModel(app)
        }
        try {
            waitUntil {
                val state = viewModel!!.state.value
                state.loaded && state.did == did && state.session != null
            }
            assertEquals(did, viewModel!!.state.value.session?.did)

            val signedOut = runBlocking {
                app.authRepository.signOutIfMatching(did, signer.alias)
            }
            assertTrue(signedOut)

            waitUntil {
                val state = viewModel!!.state.value
                state.did == null && state.session == null && !state.notice.isNullOrBlank()
            }
            assertNull(SessionStore(app.filesDir).loadSession())
        } finally {
            runBlocking {
                app.sessionCoordinatorHolder.closeAll()
                app.authRepository.signOut()
            }
            SessionStore(app.filesDir).clearSession()
            KeystoreSigner.delete(signer.alias)
        }
    }

    private fun waitUntil(timeoutMs: Long = 5_000L, condition: () -> Boolean) {
        val deadline = System.currentTimeMillis() + timeoutMs
        while (System.currentTimeMillis() < deadline) {
            if (condition()) return
            Thread.sleep(20)
        }
        assertTrue("condition was not met within ${timeoutMs}ms", condition())
    }
}
