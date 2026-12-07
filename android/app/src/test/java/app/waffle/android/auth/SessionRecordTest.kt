package app.waffle.android.auth

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

// The stored record is the only copy of a session, so its JSON has to survive a
// round trip whatever bytes the core hands back.
class SessionRecordTest {
    private val record = SessionRecord(
        did = "did:plc:abcdefghijklmnopqrstuvwx",
        pdsUrl = "https://pds.example.com",
        issuer = "https://auth.example.com",
        clientId = OAuthConfig.CLIENT_ID,
        scope = "atproto transition:generic",
        accessToken = "access-token",
        refreshToken = "refresh-token",
        expiresAtUnix = 1_800_000_000L,
        dpoPNonce = "nonce-value",
        keyAlias = "waffle.dpop.0000",
    )

    @Test
    fun roundTripsThroughJson() {
        assertEquals(record, SessionRecord.fromJson(record.toJson()))
    }

    @Test
    fun keepsEveryFieldIncludingTheNonce() {
        val decoded = SessionRecord.fromJson(record.toJson())
        assertEquals("access-token", decoded.accessToken)
        assertEquals("refresh-token", decoded.refreshToken)
        assertEquals(1_800_000_000L, decoded.expiresAtUnix)
        assertEquals("nonce-value", decoded.dpoPNonce)
        assertEquals("waffle.dpop.0000", decoded.keyAlias)
    }

    @Test
    fun rejectsARecordFromAnotherVersion() {
        val raw = record.toJson().replace("\"version\":1", "\"version\":2")
        assertThrows(IllegalArgumentException::class.java) { SessionRecord.fromJson(raw) }
    }

    @Test
    fun pendingLoginRoundTripsArbitraryStateBytes() {
        val storedState = ByteArray(64) { (it * 7).toByte() }
        val pending = PendingLogin(storedState, "waffle.dpop.0000")
        val decoded = PendingLogin.fromJson(pending.toJson())
        assertArrayEquals(storedState, decoded.storedState)
        assertEquals("waffle.dpop.0000", decoded.keyAlias)
    }
}
