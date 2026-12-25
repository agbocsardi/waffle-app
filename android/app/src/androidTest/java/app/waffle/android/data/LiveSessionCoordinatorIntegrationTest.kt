package app.waffle.android.data

import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.auth.SessionRecord
import app.waffle.android.auth.SessionStore
import app.waffle.core.mobile.Listener
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Session as CoreSession
import java.io.File
import java.util.UUID
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

// Exercises the real Go SessionCoordinator through the AAR with one shared
// coordinator feeding WaffleClient, UploadManager and ProfileClient. Proves the
// holder persists rotations through AuthRepository and stale CAS callbacks are
// rejected rather than overwriting a newer refresh token.
@RunWith(AndroidJUnit4::class)
class LiveSessionCoordinatorIntegrationTest {
    @Test
    fun oneSharedCoordinatorSerializesRotationsAndPersistsThroughAuthRepository() = runBlocking {
        val app = ApplicationProvider.getApplicationContext<WaffleApplication>()
        app.sessionCoordinatorHolder.closeAll()
        app.authRepository.signOut()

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
        val cacheDir = File(app.cacheDir, "session-coordinator-${UUID.randomUUID()}").apply { mkdirs() }
        SessionStore(app.filesDir).saveSession(session)
        val holder = app.sessionCoordinatorHolder
        try {
            val coord = holder.acquire(session) ?: error("holder refused the persisted session")
            val listener = object : Listener {
                val calls = AtomicInteger(0)
                override fun sessionChanged(updated: CoreSession?) {
                    if (updated != null) calls.incrementAndGet()
                }
                override fun dataChanged(scope: String?) = Unit
            }
            val client = Mobile.newWaffleClientWithCoordinator(coord, cacheDir.absolutePath, listener)
            val manager = Mobile.newUploadManagerWithCoordinator(coord, cacheDir.absolutePath, listener)
            val profile = Mobile.newProfileClient()
            assertNotNull(profile)

            val rotated2 = session.copy(accessToken = "access-2", refreshToken = "refresh-2")
            assertFalse(coord.updateSession("wrong-refresh", rotated2.toCoreSession()))
            assertTrue(coord.updateSession("refresh-1", rotated2.toCoreSession()))
            assertEquals("refresh-2", coord.session().getRefreshToken())
            assertEquals("refresh-2", app.authRepository.currentSession()?.refreshToken)
            assertTrue(holder.isActiveFor(did, signer.alias))

            // Both Go clients delegate to the same coordinator: stale CAS loses.
            assertFalse(client.updateSession("refresh-1", rotated2.toCoreSession()))
            val rotated3 = rotated2.copy(accessToken = "access-3", refreshToken = "refresh-3")
            assertTrue(client.updateSession("refresh-2", rotated3.toCoreSession()))
            assertEquals("refresh-3", coord.session().getRefreshToken())
            assertEquals("refresh-3", app.authRepository.currentSession()?.refreshToken)

            assertFalse(manager.updateSession("refresh-2", rotated2.toCoreSession()))
            val rotated4 = rotated3.copy(accessToken = "access-4", refreshToken = "refresh-4")
            assertTrue(manager.updateSession("refresh-3", rotated4.toCoreSession()))
            assertEquals("refresh-4", coord.session().getRefreshToken())
            assertEquals("refresh-4", app.authRepository.currentSession()?.refreshToken)

            // Shared clients do not own the coordinator, so closing one leaves
            // the shared refresh authority alive for the other clients.
            client.close()
            manager.close()
            val rotated5 = rotated4.copy(accessToken = "access-5", refreshToken = "refresh-5")
            assertTrue(coord.updateSession("refresh-4", rotated5.toCoreSession()))
            assertEquals("refresh-5", app.authRepository.currentSession()?.refreshToken)
        } finally {
            holder.closeAll()
            app.authRepository.signOut()
            SessionStore(app.filesDir).clearSession()
            KeystoreSigner.delete(signer.alias)
            cacheDir.deleteRecursively()
        }
    }
}
