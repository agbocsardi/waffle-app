package app.waffle.android.auth

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.io.File
import java.io.FileOutputStream
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

// SessionStore keeps the auth records as AES-GCM ciphertext in app-private
// storage (spec §6). The AES key is non-exportable in AndroidKeyStore, so the
// files are unreadable off this device, and allowBackup="false" in the manifest
// keeps them out of a backup. Every method blocks on the keystore or the
// filesystem, so callers use an IO dispatcher; the locks here keep two callers
// from interleaving a read-modify-write anyway.
class SessionStore(filesDir: File) {
    private val dir = File(filesDir, "auth")
    private val sessionFile = File(dir, "session.json.enc")
    private val pendingFile = File(dir, "pending.json.enc")
    private val crypto by lazy { KeystoreAesGcm.open() }

    @Synchronized
    fun loadSession(): SessionRecord? = read(sessionFile)?.let(SessionRecord::fromJson)

    @Synchronized
    fun saveSession(record: SessionRecord) = write(sessionFile, record.toJson())

    @Synchronized
    fun clearSession() {
        sessionFile.delete()
    }

    @Synchronized
    fun loadPending(): PendingLogin? = read(pendingFile)?.let(PendingLogin::fromJson)

    @Synchronized
    fun savePending(pending: PendingLogin) = write(pendingFile, pending.toJson())

    @Synchronized
    fun clearPending() {
        pendingFile.delete()
    }

    private fun read(file: File): String? {
        if (!file.exists()) return null
        return crypto.decrypt(file.readBytes()).decodeToString()
    }

    // write lands the new record through a temporary file, so a crash mid-write
    // leaves the previous record intact instead of half a token.
    private fun write(file: File, text: String) {
        dir.mkdirs()
        val tmp = File(dir, file.name + ".tmp")
        FileOutputStream(tmp).use { out ->
            out.write(crypto.encrypt(text.encodeToByteArray()))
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

// KeystoreAesGcm seals records with a non-exportable AES-256-GCM keystore key.
internal class KeystoreAesGcm(private val key: SecretKey) {
    fun encrypt(plain: ByteArray): ByteArray {
        val cipher = Cipher.getInstance(TRANSFORM)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        return cipher.iv + cipher.doFinal(plain)
    }

    fun decrypt(blob: ByteArray): ByteArray {
        require(blob.size > IV_BYTES) { "encrypted record is truncated" }
        val cipher = Cipher.getInstance(TRANSFORM)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(TAG_BITS, blob, 0, IV_BYTES))
        return cipher.doFinal(blob, IV_BYTES, blob.size - IV_BYTES)
    }

    companion object {
        private const val TRANSFORM = "AES/GCM/NoPadding"
        private const val IV_BYTES = 12
        private const val TAG_BITS = 128
        private const val ALIAS = "waffle.session.aes"

        fun open(): KeystoreAesGcm {
            val store = KeyStore.getInstance("AndroidKeyStore").apply { load(null) }
            val existing = (store.getEntry(ALIAS, null) as? KeyStore.SecretKeyEntry)?.secretKey
            return KeystoreAesGcm(existing ?: generate())
        }

        private fun generate(): SecretKey {
            val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, "AndroidKeyStore")
            generator.init(
                KeyGenParameterSpec.Builder(
                    ALIAS,
                    KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
                )
                    .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                    .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                    .setKeySize(256)
                    .build()
            )
            return generator.generateKey()
        }
    }
}
