package app.waffle.android.auth

import java.math.BigInteger

// encodeCoordinate renders a P-256 coordinate the way the core's DPoPSigner
// wants it: exactly 32 big-endian bytes. BigInteger.toByteArray carries a sign
// byte that has to be dropped, and short values have to be zero-padded; the
// core rejects any other width before it sends a request.
fun encodeCoordinate(value: BigInteger, size: Int = 32): ByteArray {
    require(value.signum() >= 0) { "coordinate is negative" }
    val raw = value.toByteArray()
    val unsigned = if (raw.size > 1 && raw[0] == 0.toByte()) raw.copyOfRange(1, raw.size) else raw
    require(unsigned.size <= size) { "coordinate is ${unsigned.size} bytes, wider than $size" }
    return ByteArray(size - unsigned.size) + unsigned
}
