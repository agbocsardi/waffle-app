package app.waffle.android.auth

import app.waffle.android.data.AccountScope
import app.waffle.core.mobile.Keyring
import app.waffle.core.mobile.Mobile
import java.io.File
import java.io.FileOutputStream
import java.util.Base64
import org.json.JSONObject

// KeyringBackupRecord is the per-account recovery backup persisted under
// AndroidKeyStore AES-256-GCM so the unlocked PQ Keyring survives process
// restarts without exposing private key material in plaintext or across
// accounts.
data class KeyringBackupRecord(
    val did: String,
    val backupJson: ByteArray,
    val recoveryKey: ByteArray,
) {
    fun toJson(): String = JSONObject().apply {
        put(VERSION, 1)
        put("did", did)
        put("backupJson", Base64.getEncoder().encodeToString(backupJson))
        put("recoveryKey", Base64.getEncoder().encodeToString(recoveryKey))
    }.toString()

    override fun equals(other: Any?): Boolean {
        if (this === other) return true
        if (other !is KeyringBackupRecord) return false
        return did == other.did &&
            backupJson.contentEquals(other.backupJson) &&
            recoveryKey.contentEquals(other.recoveryKey)
    }

    override fun hashCode(): Int {
        var result = did.hashCode()
        result = 31 * result + backupJson.contentHashCode()
        result = 31 * result + recoveryKey.contentHashCode()
        return result
    }

    companion object {
        private const val VERSION = "version"

        fun fromJson(raw: String): KeyringBackupRecord {
            val json = JSONObject(raw)
            val version = json.optInt(VERSION)
            require(version == 1) { "keyring record version $version is not readable" }
            val did = json.getString("did").trim()
            require(did.isNotEmpty()) { "keyring record is missing its DID" }
            val backupJson = Base64.getDecoder().decode(json.getString("backupJson"))
            val recoveryKey = Base64.getDecoder().decode(json.getString("recoveryKey"))
            require(backupJson.isNotEmpty()) { "keyring record is missing backupJson" }
            require(recoveryKey.isNotEmpty()) { "keyring record is missing recoveryKey" }
            return KeyringBackupRecord(did = did, backupJson = backupJson, recoveryKey = recoveryKey)
        }
    }
}

// KeyringStore manages per-account post-quantum Keyring initialization,
// AndroidKeyStore-backed persistence, rotation, and recovery using the core's
// existing keyring APIs unchanged.
class KeyringStore(private val filesDir: File) {
    private val crypto by lazy { KeystoreAesGcm.open() }

    @Synchronized
    fun loadExisting(did: String): Keyring {
        val file = AccountScope.keyringFile(filesDir, did)
        require(file.isFile) { "No saved keyring for this account." }
        val record = read(file)
        require(record.did == did) { "keyring DID mismatch" }
        return Mobile.openKeyringWithRecovery(did, record.recoveryKey, record.backupJson)
    }

    // createNew is only for an account confirmed to have no remote keyBackup.
    // Existing accounts must recover explicitly with their recovery key or
    // passphrase rather than silently replacing keys.
    @Synchronized
    fun createNew(did: String): Keyring {
        val file = AccountScope.keyringFile(filesDir, did)
        require(!file.isFile) { "A keyring already exists for this account." }
        val created = Mobile.generateKeyring()
        persistLocked(did, created)
        return created
    }

    @Synchronized
    fun backupJsonForPublish(did: String): ByteArray? {
        val file = AccountScope.keyringFile(filesDir, did)
        if (!file.isFile) return null
        val record = read(file)
        require(record.did == did) { "keyring DID mismatch" }
        return record.backupJson
    }

    @Synchronized
    fun recoveryKeyText(did: String): String? {
        val file = AccountScope.keyringFile(filesDir, did)
        if (!file.isFile) return null
        val record = read(file)
        require(record.did == did) { "keyring DID mismatch" }
        return Base64.getEncoder().encodeToString(record.recoveryKey)
    }

    @Synchronized
    fun restoreWithRecovery(did: String, recoveryKey: ByteArray, backupJson: ByteArray): Keyring {
        val opened = Mobile.openKeyringWithRecovery(did, recoveryKey, backupJson)
        write(AccountScope.keyringFile(filesDir, did), KeyringBackupRecord(did, backupJson, recoveryKey))
        return opened
    }

    @Synchronized
    fun restoreWithRecoveryKeyText(did: String, recoveryKeyText: String, backupJson: ByteArray): Keyring {
        val recoveryKey = decodeRecoveryKey(recoveryKeyText)
        return restoreWithRecovery(did, recoveryKey, backupJson)
    }

    @Synchronized
    fun restoreWithPassphrase(did: String, passphrase: String, backupJson: ByteArray): Keyring {
        val opened = Mobile.openKeyringWithPassphrase(did, passphrase, backupJson)
        persistLocked(did, opened)
        return opened
    }

    @Synchronized
    fun sealPassphraseBackup(keyring: Keyring, did: String, passphrase: String): ByteArray =
        keyring.sealBackupWithPassphrase(did, passphrase)

    @Synchronized
    fun rotateAndSave(keyring: Keyring, did: String) {
        keyring.rotate()
        persistLocked(did, keyring)
    }

    @Synchronized
    fun hasLocalKeyring(did: String): Boolean = AccountScope.keyringFile(filesDir, did).isFile

    @Synchronized
    fun delete(did: String) {
        AccountScope.keyringFile(filesDir, did).delete()
    }

    private fun persistLocked(did: String, keyring: Keyring) {
        val sealed = keyring.sealBackupWithRecovery(did)
        val record = KeyringBackupRecord(
            did = did,
            backupJson = sealed.getBackupJSON(),
            recoveryKey = sealed.getRecoveryKey(),
        )
        write(AccountScope.keyringFile(filesDir, did), record)
    }

    private fun decodeRecoveryKey(input: String): ByteArray {
        val cleaned = input.filterNot { it.isWhitespace() }
        require(cleaned.isNotEmpty()) { "Recovery key is required." }
        val decoded = runCatching { Base64.getDecoder().decode(cleaned) }
            .recoverCatching { Base64.getUrlDecoder().decode(cleaned) }
            .recoverCatching { decodeHex(cleaned) }
            .getOrElse { throw IllegalArgumentException("Recovery key is not valid Base64 or hex.") }
        require(decoded.size == 32) { "Recovery key must be 32 bytes." }
        return decoded
    }

    private fun decodeHex(raw: String): ByteArray {
        require(raw.length == 64) { "Recovery key hex must be 64 characters." }
        val out = ByteArray(raw.length / 2)
        for (i in out.indices) {
            val hi = Character.digit(raw[i * 2], 16)
            val lo = Character.digit(raw[i * 2 + 1], 16)
            require(hi >= 0 && lo >= 0) { "Recovery key hex is invalid." }
            out[i] = ((hi shl 4) or lo).toByte()
        }
        return out
    }

    private fun read(file: File): KeyringBackupRecord =
        KeyringBackupRecord.fromJson(crypto.decrypt(file.readBytes()).decodeToString())

    private fun write(file: File, record: KeyringBackupRecord) {
        file.parentFile?.mkdirs()
        val tmp = File(file.parentFile, file.name + ".tmp")
        FileOutputStream(tmp).use { out ->
            out.write(crypto.encrypt(record.toJson().encodeToByteArray()))
            out.fd.sync()
        }
        if (!tmp.renameTo(file)) {
            file.delete()
            if (!tmp.renameTo(file)) {
                tmp.delete()
                error("cannot replace ${file.name}")
            }
        }
    }
}
