package app.waffle.android.auth

import app.waffle.core.mobile.Session
import java.util.Base64
import org.json.JSONObject

// SessionRecord is the stored session of spec §6: the core's Session plus the
// keystore tag of the DPoP key it belongs to. It holds no key material, so the
// only way to use these tokens is on this device with that keystore entry.
data class SessionRecord(
    val did: String,
    val pdsUrl: String,
    val issuer: String,
    val clientId: String,
    val scope: String,
    val accessToken: String,
    val refreshToken: String,
    val expiresAtUnix: Long,
    val dpoPNonce: String,
    val keyAlias: String,
) {
    fun toJson(): String = JSONObject().apply {
        put(VERSION, 1)
        put("did", did)
        put("pdsUrl", pdsUrl)
        put("issuer", issuer)
        put("clientId", clientId)
        put("scope", scope)
        put("accessToken", accessToken)
        put("refreshToken", refreshToken)
        put("expiresAtUnix", expiresAtUnix)
        put("dpoPNonce", dpoPNonce)
        put("keyAlias", keyAlias)
    }.toString()

    fun toCoreSession(): Session {
        // Use an explicit local receiver: inside Session.apply, Java synthetic
        // properties such as did/pdsUrl would shadow SessionRecord's fields and
        // copy empty defaults back into the core session.
        val record = this
        return Session().apply {
            setDID(record.did)
            setPDSURL(record.pdsUrl)
            setIssuer(record.issuer)
            setClientID(record.clientId)
            setScope(record.scope)
            setAccessToken(record.accessToken)
            setRefreshToken(record.refreshToken)
            setExpiresAtUnix(record.expiresAtUnix)
            setDPoPNonce(record.dpoPNonce)
        }
    }

    companion object {
        private const val VERSION = "version"

        fun fromCore(session: Session, keyAlias: String): SessionRecord = SessionRecord(
            did = session.getDID(),
            pdsUrl = session.getPDSURL(),
            issuer = session.getIssuer(),
            clientId = session.getClientID(),
            scope = session.getScope(),
            accessToken = session.getAccessToken(),
            refreshToken = session.getRefreshToken(),
            expiresAtUnix = session.getExpiresAtUnix(),
            dpoPNonce = session.getDPoPNonce(),
            keyAlias = keyAlias,
        )

        fun fromJson(raw: String): SessionRecord {
            val json = JSONObject(raw)
            val version = json.optInt(VERSION)
            require(version == 1) { "session record version $version is not readable" }
            return SessionRecord(
                did = json.getString("did"),
                pdsUrl = json.getString("pdsUrl"),
                issuer = json.getString("issuer"),
                clientId = json.getString("clientId"),
                scope = json.getString("scope"),
                accessToken = json.getString("accessToken"),
                refreshToken = json.getString("refreshToken"),
                expiresAtUnix = json.getLong("expiresAtUnix"),
                dpoPNonce = json.optString("dpoPNonce"),
                keyAlias = json.getString("keyAlias"),
            )
        }
    }
}

// PendingLogin is what survives the trip through the browser: the core's opaque
// StoredState blob (state, PKCE verifier, issuer, expected DID, nonce) and the
// alias of the DPoP key it was started with. Also no key material.
class PendingLogin(val storedState: ByteArray, val keyAlias: String) {
    fun toJson(): String = JSONObject().apply {
        put("version", 1)
        put("storedState", Base64.getEncoder().encodeToString(storedState))
        put("keyAlias", keyAlias)
    }.toString()

    companion object {
        fun fromJson(raw: String): PendingLogin {
            val json = JSONObject(raw)
            require(json.optInt("version") == 1) { "pending login record is not readable" }
            return PendingLogin(
                storedState = Base64.getDecoder().decode(json.getString("storedState")),
                keyAlias = json.getString("keyAlias"),
            )
        }
    }
}
