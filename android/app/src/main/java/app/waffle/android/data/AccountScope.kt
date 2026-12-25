package app.waffle.android.data

import java.io.File
import java.security.MessageDigest

// Per-account storage paths keyed by a SHA-256 hash of the account DID so
// switching accounts or signing out can never leak cache, staging, keyring, or
// profile state between accounts.
object AccountScope {
    fun accountKey(did: String): String {
        val trimmed = did.trim()
        require(trimmed.isNotEmpty()) { "account DID must not be blank" }
        val digest = MessageDigest.getInstance("SHA-256").digest(trimmed.toByteArray(Charsets.UTF_8))
        return buildString(digest.size * 2) {
            for (b in digest) {
                val v = b.toInt() and 0xff
                append(HEX[v ushr 4])
                append(HEX[v and 0x0f])
            }
        }
    }

    fun cacheDir(filesDir: File, did: String): File =
        File(File(filesDir, CACHE_ROOT), accountKey(did))

    fun demoCacheDir(filesDir: File): File =
        File(File(filesDir, CACHE_ROOT), DEMO_DIR)

    fun keyringFile(filesDir: File, did: String): File =
        File(File(filesDir, AUTH_DIR), "keyring-${accountKey(did)}.json.enc")

    fun stagingDir(filesDir: File, did: String, tag: String): File =
        File(File(File(filesDir, STAGING_ROOT), accountKey(did)), tag)

    fun profileDir(filesDir: File, did: String?): File =
        if (did.isNullOrBlank()) {
            File(File(filesDir, PROFILE_ROOT), DEMO_DIR)
        } else {
            File(File(filesDir, PROFILE_ROOT), accountKey(did))
        }

    private const val CACHE_ROOT = "waffle-cache"
    private const val AUTH_DIR = "auth"
    private const val STAGING_ROOT = "staging"
    private const val PROFILE_ROOT = "profile"
    private const val DEMO_DIR = "demo"
    private const val HEX = "0123456789abcdef"
}
