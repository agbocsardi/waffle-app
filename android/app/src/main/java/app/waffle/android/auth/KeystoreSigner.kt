package app.waffle.android.auth

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import app.waffle.core.mobile.DPoPSigner
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.Signature
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import java.util.UUID

// KeystoreSigner is the per-login DPoP key of spec §5: one non-exportable
// P-256 key in AndroidKeyStore, StrongBox-backed where the device has a secure
// element. The core hashes the JWT signing input and hands over the digest, so
// the key is created with DIGEST_NONE and signed with NONEwithECDSA, which is
// the pair of APIs that yields a DER signature over an already-computed digest.
class KeystoreSigner private constructor(
    val alias: String,
    private val keyStore: KeyStore,
) : DPoPSigner {

    private val publicKey: ECPublicKey = run {
        val certificate = keyStore.getCertificate(alias) ?: error("DPoP key $alias is missing")
        certificate.publicKey as ECPublicKey
    }

    override fun publicKeyX(): ByteArray = encodeCoordinate(publicKey.w.affineX)

    override fun publicKeyY(): ByteArray = encodeCoordinate(publicKey.w.affineY)

    override fun sign(digest: ByteArray): ByteArray {
        val entry = keyStore.getEntry(alias, null) as? KeyStore.PrivateKeyEntry
            ?: error("DPoP key $alias is missing")
        return Signature.getInstance(SIGNATURE).run {
            initSign(entry.privateKey)
            update(digest)
            sign()
        }
    }

    companion object {
        private const val KEYSTORE = "AndroidKeyStore"
        private const val SIGNATURE = "NONEwithECDSA"
        private const val CURVE = "secp256r1"

        // create mints a fresh key per sign-in, as spec §5 requires: a second
        // account on the same device gets its own key and its own tokens.
        fun create(): KeystoreSigner {
            val alias = ALIAS_PREFIX + UUID.randomUUID()
            val ok = generate(alias, strongBox = true) || generate(alias, strongBox = false)
            check(ok) { "AndroidKeyStore could not create a P-256 DPoP key" }
            return open(alias)
        }

        fun open(alias: String): KeystoreSigner = KeystoreSigner(alias, keyStore())

        fun delete(alias: String) {
            keyStore().deleteEntry(alias)
        }

        // deleteUnreferenced removes DPoP keys left behind by an attempt that
        // died before its alias was stored, or by an unreadable record.
        fun deleteUnreferenced(keep: Set<String>) {
            val store = keyStore()
            store.aliases().toList()
                .filter { it.startsWith(ALIAS_PREFIX) && it !in keep }
                .forEach { store.deleteEntry(it) }
        }

        private const val ALIAS_PREFIX = "waffle.dpop."

        private fun keyStore(): KeyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }

        // generate reports false when the device has no StrongBox, or its slot
        // is unavailable; the caller retries in the TEE, whose private scalar is
        // also unexportable, rather than failing sign-in outright.
        private fun generate(alias: String, strongBox: Boolean): Boolean = try {
            val generator = KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, KEYSTORE)
            generator.initialize(
                KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
                    .setAlgorithmParameterSpec(ECGenParameterSpec(CURVE))
                    .setDigests(KeyProperties.DIGEST_NONE)
                    // minSdk 29, so the StrongBox parameter is always available.
                    .setIsStrongBoxBacked(strongBox)
                    .build()
            )
            generator.generateKeyPair()
            true
        } catch (e: Exception) {
            // A failed attempt can leave a partial alias behind, which would
            // block the retry, so it is removed before reporting the failure.
            delete(alias)
            false
        }
    }
}
