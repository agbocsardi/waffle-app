package app.waffle.android.auth

import androidx.test.ext.junit.runners.AndroidJUnit4
import java.math.BigInteger
import java.security.AlgorithmParameters
import java.security.KeyFactory
import java.security.MessageDigest
import java.security.Signature
import java.security.spec.ECGenParameterSpec
import java.security.spec.ECParameterSpec
import java.security.spec.ECPoint
import java.security.spec.ECPublicKeySpec
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

// The keystore signer only exists on a device, so this runs there: it proves the
// key signs the digest the core hands over, that the signature is DER, and that
// the 32-byte coordinates the core receives rebuild the same public key.
@RunWith(AndroidJUnit4::class)
class KeystoreSignerTest {
    @Test
    fun signsADigestThatVerifiesWithThePublishedCoordinates() {
        val signer = KeystoreSigner.create()
        try {
            val x = signer.publicKeyX()
            val y = signer.publicKeyY()
            assertEquals(32, x.size)
            assertEquals(32, y.size)

            val message = "waffle dpop".toByteArray()
            val digest = MessageDigest.getInstance("SHA-256").digest(message)
            val signature = signer.sign(digest)

            // DER is SEQUENCE (0x30) of two INTEGERs; a raw r‖s would be 64 bytes.
            assertEquals(0x30, signature[0].toInt())
            assertFalse("signature should not be raw r‖s", signature.size == 64)

            // The key signs a prehashed digest, so the same signature verifies
            // as SHA256withECDSA over the message it was hashed from.
            val verifier = Signature.getInstance("SHA256withECDSA")
            verifier.initVerify(publicKey(x, y))
            verifier.update(message)
            assertTrue("signature must verify with the published coordinates", verifier.verify(signature))
        } finally {
            KeystoreSigner.delete(signer.alias)
        }
    }

    @Test
    fun signsAFreshSignatureEachTime() {
        val signer = KeystoreSigner.create()
        try {
            val digest = MessageDigest.getInstance("SHA-256").digest("same".toByteArray())
            assertFalse(
                signer.sign(digest).contentEquals(signer.sign(digest)),
            )
        } finally {
            KeystoreSigner.delete(signer.alias)
        }
    }

    @Test
    fun reopensTheSameKeyByAlias() {
        val signer = KeystoreSigner.create()
        try {
            val reopened = KeystoreSigner.open(signer.alias)
            assertArrayEquals(signer.publicKeyX(), reopened.publicKeyX())
            assertArrayEquals(signer.publicKeyY(), reopened.publicKeyY())
        } finally {
            KeystoreSigner.delete(signer.alias)
        }
    }

    @Test
    fun deletingTheAliasMakesItUnusable() {
        val signer = KeystoreSigner.create()
        KeystoreSigner.delete(signer.alias)
        val failure = runCatching { KeystoreSigner.open(signer.alias) }.exceptionOrNull()
        assertTrue("opening a deleted key should fail", failure is IllegalStateException)
    }

    private fun publicKey(x: ByteArray, y: ByteArray): java.security.PublicKey {
        val params = AlgorithmParameters.getInstance("EC")
            .apply { init(ECGenParameterSpec("secp256r1")) }
            .getParameterSpec(ECParameterSpec::class.java)
        val point = ECPoint(BigInteger(1, x), BigInteger(1, y))
        return KeyFactory.getInstance("EC").generatePublic(ECPublicKeySpec(point, params))
    }
}
