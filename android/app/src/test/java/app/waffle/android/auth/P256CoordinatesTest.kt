package app.waffle.android.auth

import java.math.BigInteger
import java.security.KeyPairGenerator
import java.security.interfaces.ECPublicKey
import java.security.spec.ECGenParameterSpec
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

// The core requires both DPoP coordinates to be exactly 32 big-endian bytes and
// a point on P-256, so the encoding is checked here rather than on a device.
class P256CoordinatesTest {
    @Test
    fun padsShortCoordinates() {
        val encoded = encodeCoordinate(BigInteger.ONE)
        assertEquals(32, encoded.size)
        assertArrayEquals(ByteArray(31) + 1.toByte(), encoded)
    }

    @Test
    fun dropsTheSignByte() {
        // 2^255 is 32 significant bytes but BigInteger holds 33, with a leading 0.
        val value = BigInteger.ONE.shiftLeft(255)
        assertEquals(33, value.toByteArray().size)
        val encoded = encodeCoordinate(value)
        assertEquals(32, encoded.size)
        assertEquals(0x80.toByte(), encoded[0])
    }

    @Test
    fun encodesAllOnesAsFullWidth() {
        val encoded = encodeCoordinate(BigInteger.ONE.shiftLeft(256) - BigInteger.ONE)
        assertEquals(32, encoded.size)
        assertTrue(encoded.all { it == 0xFF.toByte() })
    }

    @Test
    fun rejectsCoordinatesWiderThan32Bytes() {
        assertThrows(IllegalArgumentException::class.java) {
            encodeCoordinate(BigInteger.ONE.shiftLeft(256))
        }
    }

    @Test
    fun encodesAGeneratedP256PublicKey() {
        val generator = KeyPairGenerator.getInstance("EC")
        generator.initialize(ECGenParameterSpec("secp256r1"))
        val publicKey = generator.generateKeyPair().public as ECPublicKey
        assertEquals(32, encodeCoordinate(publicKey.w.affineX).size)
        assertEquals(32, encodeCoordinate(publicKey.w.affineY).size)
    }
}
