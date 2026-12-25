package app.waffle.android.upload

// CodecContract parses the small parts of ISOBMFF codec configuration records
// (hvcC and esds/AudioSpecificConfig) needed to enforce spec/media.md:
// HEVC Main profile hvc1 video and AAC-LC mp4a audio.
internal object CodecContract {
    const val MAX_FRAME_RATE = 30.0

    data class HevcProfile(
        val profileSpace: Int,
        val tierFlag: Int,
        val profileIdc: Int,
    ) {
        val isMain: Boolean get() = profileSpace == 0 && profileIdc == 1
    }

    data class EsdsInfo(
        val objectTypeIndication: Int,
        val audioObjectType: Int?,
    ) {
        val isAacLc: Boolean get() = objectTypeIndication == 0x40 && audioObjectType == 2
    }

    private data class Descriptor(
        val tag: Int,
        val payloadStart: Int,
        val payloadEnd: Int,
    ) {
        val end: Int get() = payloadEnd
    }

    fun parseHevcProfile(hvcC: ByteArray): HevcProfile? {
        if (hvcC.size < 23) return null
        val configurationVersion = hvcC[0].toInt() and 0xff
        if (configurationVersion != 1) return null
        val profileByte = hvcC[1].toInt() and 0xff
        return HevcProfile(
            profileSpace = profileByte ushr 6,
            tierFlag = (profileByte ushr 5) and 0x1,
            profileIdc = profileByte and 0x1f,
        )
    }

    fun requireHevcMainHvcC(hvcC: ByteArray) {
        val profile = parseHevcProfile(hvcC)
            ?: throw IllegalArgumentException(
                "HEVC decoder configuration is missing or unreadable (need hvcC record)",
            )
        require(profile.isMain) {
            "HEVC configuration must be Main profile (found profile_space=${profile.profileSpace}, profile_idc=${profile.profileIdc})"
        }
    }

    fun isMainHevcProfile(profileIdc: Int, profileSpace: Int = 0): Boolean =
        profileSpace == 0 && profileIdc == 1

    fun parseAacObjectType(asc: ByteArray): Int? {
        if (asc.isEmpty()) return null
        val reader = BitReader(asc)
        val base = reader.read(5) ?: return null
        return if (base == 31) {
            reader.read(6)?.plus(32)
        } else {
            base
        }
    }

    fun requireAacLcAsc(asc: ByteArray) {
        val objectType = parseAacObjectType(asc)
            ?: throw IllegalArgumentException("AAC AudioSpecificConfig is missing or unreadable")
        require(objectType == 2) {
            "audio configuration must be AAC-LC (object type 2, found $objectType)"
        }
    }

    fun parseEsds(esds: ByteArray): EsdsInfo? {
        if (esds.size < 5) return null
        val es = readDescriptor(esds, 4, esds.size) ?: return null
        if (es.tag != 0x03) return null
        var p = es.payloadStart
        val end = es.payloadEnd
        if (p + 3 > end) return null
        p += 2 // ES_ID
        val flags = esds[p].toInt() and 0xff
        p++
        if (flags and 0x80 != 0) {
            if (p + 2 > end) return null
            p += 2
        }
        if (flags and 0x40 != 0) {
            if (p >= end) return null
            val n = esds[p].toInt() and 0xff
            p += 1
            if (p + n > end) return null
            p += n
        }
        if (flags and 0x20 != 0) {
            if (p + 2 > end) return null
            p += 2
        }
        while (p < end) {
            val d = readDescriptor(esds, p, end) ?: return null
            if (d.tag == 0x04) {
                if (d.payloadEnd - d.payloadStart < 13) return null
                val objectType = esds[d.payloadStart].toInt() and 0xff
                var q = d.payloadStart + 13
                var audioObjectType: Int? = null
                while (q < d.payloadEnd) {
                    val nested = readDescriptor(esds, q, d.payloadEnd) ?: break
                    if (nested.tag == 0x05) {
                        val slice = esds.copyOfRange(nested.payloadStart, nested.payloadEnd)
                        audioObjectType = parseAacObjectType(slice)
                    }
                    q = nested.end
                }
                return EsdsInfo(objectTypeIndication = objectType, audioObjectType = audioObjectType)
            }
            p = d.end
        }
        return null
    }

    fun requireAacLcEsds(esds: ByteArray) {
        val info = parseEsds(esds)
            ?: throw IllegalArgumentException("mp4a sample entry has missing or unreadable esds")
        require(info.objectTypeIndication == 0x40) {
            "audio configuration must be MPEG-4 AAC (objectTypeIndication 0x40, found 0x${info.objectTypeIndication.toString(16)})"
        }
        require(info.audioObjectType == 2) {
            "audio configuration must be AAC-LC (object type 2, found ${info.audioObjectType})"
        }
    }

    private fun readDescriptor(data: ByteArray, start: Int, end: Int): Descriptor? {
        if (start + 2 > end) return null
        val tag = data[start].toInt() and 0xff
        var p = start + 1
        var size = 0
        var count = 0
        while (true) {
            if (count >= 4 || p >= end) return null
            val b = data[p].toInt() and 0xff
            p++
            size = (size shl 7) or (b and 0x7f)
            count++
            if (b and 0x80 == 0) break
        }
        if (size < 0 || p + size > end) return null
        return Descriptor(tag = tag, payloadStart = p, payloadEnd = p + size)
    }

    private class BitReader(private val data: ByteArray) {
        private var bitOffset = 0

        fun read(count: Int): Int? {
            if (count <= 0 || bitOffset + count > data.size * 8) return null
            var value = 0
            repeat(count) {
                val byte = data[bitOffset ushr 3].toInt() and 0xff
                val bit = (byte ushr (7 - (bitOffset and 7))) and 1
                value = (value shl 1) or bit
                bitOffset++
            }
            return value
        }
    }
}
