package app.waffle.android.auth

import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import java.io.File
import java.util.UUID
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Test
import org.junit.runner.RunWith

// SessionStore needs the Keystore for its AES key, so it is covered on a device:
// the record must survive a round trip, be unreadable as plaintext on disk, and
// disappear with the key it belongs to on sign-out.
@RunWith(AndroidJUnit4::class)
class SessionStoreTest {
    private val root = File(
        ApplicationProvider.getApplicationContext<android.app.Application>().cacheDir,
        "session-store-" + UUID.randomUUID(),
    )

    private val record = SessionRecord(
        did = "did:plc:abcdefghijklmnopqrstuvwx",
        pdsUrl = "https://pds.example.com",
        issuer = "https://auth.example.com",
        clientId = OAuthConfig.CLIENT_ID,
        scope = "atproto transition:generic",
        accessToken = "access-token-that-must-not-be-readable",
        refreshToken = "refresh-token",
        expiresAtUnix = 1_800_000_000L,
        dpoPNonce = "nonce-value",
        keyAlias = "waffle.dpop.test",
    )

    @After
    fun cleanUp() {
        root.deleteRecursively()
    }

    @Test
    fun roundTripsTheSession() {
        val store = SessionStore(root)
        assertNull(store.loadSession())
        store.saveSession(record)
        assertEquals(record, store.loadSession())
    }

    @Test
    fun keepsTheRecordOffThePlaintextDisk() {
        val store = SessionStore(root)
        store.saveSession(record)
        val files = File(root, "auth").listFiles().orEmpty()
        assertEquals(1, files.size)
        assertFalse(files[0].readBytes().decodeToString().contains(record.accessToken))
    }

    @Test
    fun replacesThePreviousRecordAtomically() {
        val store = SessionStore(root)
        store.saveSession(record)
        val rotated = record.copy(accessToken = "second-token", refreshToken = "second-refresh")
        store.saveSession(rotated)
        assertEquals(rotated, store.loadSession())
        assertEquals(1, File(root, "auth").listFiles().orEmpty().size)
    }

    @Test
    fun clearsTheSession() {
        val store = SessionStore(root)
        store.saveSession(record)
        store.clearSession()
        assertNull(store.loadSession())
    }

    @Test
    fun roundTripsAndClearsAPendingLogin() {
        val store = SessionStore(root)
        val storedState = ByteArray(128) { it.toByte() }
        assertNull(store.loadPending())
        store.savePending(PendingLogin(storedState, "waffle.dpop.test"))
        assertEquals("waffle.dpop.test", store.loadPending()?.keyAlias)
        assertEquals(
            storedState.asList(),
            store.loadPending()?.storedState?.toList(),
        )
        store.clearPending()
        assertNull(store.loadPending())
    }
}
