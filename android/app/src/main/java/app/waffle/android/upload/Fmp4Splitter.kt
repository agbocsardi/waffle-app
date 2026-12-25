package app.waffle.android.upload

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import org.json.JSONArray

// Pure ISO-BMFF (CMAF / fragmented MP4) splitter that turns a fragmented MP4
// stream (ftyp + moov + (styp?/sidx?/moof + mdat)+) into the staging directory
// layout expected by core's UploadManager.PrepareSend:
//   init.mp4
//   seg-0.m4s .. seg-(n-1).m4s
//   durations.json  (JSON array of int64 ms per segment)
object Fmp4Splitter {
    const val MAX_INIT_BYTES = 200_000
    const val MAX_SEGMENT_BYTES = 5_000_000
    const val MAX_SEGMENTS = 1000
    const val MIN_SEGMENT_DURATION_MS = 1L
    const val MAX_SEGMENT_DURATION_MS = 60_000L

    data class StagedFmp4(
        val init: ByteArray,
        val segments: List<ByteArray>,
        val durationsMs: List<Long>,
    )

    fun split(fmp4: ByteArray, fallbackDurationMs: Long = 6_000L): StagedFmp4 {
        val topBoxes = parseBoxes(fmp4, 0, fmp4.size)
        require(topBoxes.isNotEmpty()) { "empty fragmented MP4 stream" }

        val initOut = ByteArrayOutputStream()
        var moovBox: Box? = null
        val segments = mutableListOf<ByteArray>()
        val durations = mutableListOf<Long>()

        var i = 0
        while (i < topBoxes.size) {
            val box = topBoxes[i]
            when (box.type) {
                "ftyp" -> {
                    initOut.write(fmp4, box.offset, box.size)
                    i++
                }
                "moov" -> {
                    moovBox = box
                    initOut.write(fmp4, box.offset, box.size)
                    i++
                }
                "styp", "sidx", "moof" -> {
                    val segOut = ByteArrayOutputStream()
                    var moofBox: Box? = null
                    while (i < topBoxes.size && topBoxes[i].type in setOf("styp", "sidx", "moof")) {
                        val current = topBoxes[i]
                        if (current.type == "moof") moofBox = current
                        segOut.write(fmp4, current.offset, current.size)
                        i++
                        if (moofBox != null) break
                    }
                    require(moofBox != null) { "fragment missing moof box" }
                    require(i < topBoxes.size && topBoxes[i].type == "mdat") {
                        "fragment moof must be followed by mdat"
                    }
                    val mdat = topBoxes[i]
                    segOut.write(fmp4, mdat.offset, mdat.size)
                    i++
                    val segBytes = segOut.toByteArray()
                    require(segBytes.size <= MAX_SEGMENT_BYTES) {
                        "segment ${segments.size} exceeds $MAX_SEGMENT_BYTES bytes (${segBytes.size})"
                    }
                    segments += segBytes
                    durations += extractFragmentDurationMs(fmp4, moovBox, moofBox)
                        ?.coerceIn(MIN_SEGMENT_DURATION_MS, MAX_SEGMENT_DURATION_MS)
                        ?: fallbackDurationMs.coerceIn(MIN_SEGMENT_DURATION_MS, MAX_SEGMENT_DURATION_MS)
                }
                else -> i++
            }
        }

        val initBytes = initOut.toByteArray()
        require(moovBox != null && initBytes.isNotEmpty()) { "fragmented MP4 missing init (ftyp/moov)" }
        require(initBytes.size <= MAX_INIT_BYTES) {
            "init.mp4 exceeds $MAX_INIT_BYTES bytes (${initBytes.size})"
        }
        require(segments.isNotEmpty() && segments.size <= MAX_SEGMENTS) {
            "segment count ${segments.size} out of range [1, $MAX_SEGMENTS]"
        }
        return StagedFmp4(init = initBytes, segments = segments, durationsMs = durations)
    }

    fun writeStagingDir(staged: StagedFmp4, dir: File): File {
        dir.mkdirs()
        writeAtomic(File(dir, "init.mp4"), staged.init)
        staged.segments.forEachIndexed { idx, bytes ->
            writeAtomic(File(dir, "seg-$idx.m4s"), bytes)
        }
        val arr = JSONArray()
        staged.durationsMs.forEach { arr.put(it) }
        writeAtomic(File(dir, "durations.json"), arr.toString().toByteArray(Charsets.UTF_8))
        return dir
    }

    private fun writeAtomic(target: File, data: ByteArray) {
        val tmp = File(target.parentFile, "${target.name}.tmp")
        FileOutputStream(tmp).use { out ->
            out.write(data)
            out.fd.sync()
        }
        if (!tmp.renameTo(target)) {
            target.delete()
            if (!tmp.renameTo(target)) {
                tmp.delete()
                error("failed to write ${target.name}")
            }
        }
    }

    private data class Box(val type: String, val offset: Int, val headerSize: Int, val size: Int) {
        val payloadOffset: Int get() = offset + headerSize
        val end: Int get() = offset + size
    }

    private data class TrackTiming(
        val trackId: Int,
        val isVideo: Boolean,
        val timescale: Long,
        val defaultSampleDuration: Long,
    )

    private fun extractFragmentDurationMs(data: ByteArray, moov: Box?, moof: Box): Long? {
        if (moov == null) return null
        val tracks = parseTrackTimings(data, moov)
        if (tracks.isEmpty()) return null
        val preferred = tracks.firstOrNull { it.isVideo } ?: tracks.first()

        val trafs = parseBoxes(data, moof.payloadOffset, moof.end).filter { it.type == "traf" }
        var matchedTicks: Long? = null
        var matchedTimescale: Long = preferred.timescale

        for (traf in trafs) {
            val children = parseBoxes(data, traf.payloadOffset, traf.end)
            val tfhd = children.firstOrNull { it.type == "tfhd" } ?: continue
            val (trackId, tfhdDefaultDuration) = parseTfhd(data, tfhd) ?: continue
            val timing = tracks.firstOrNull { it.trackId == trackId } ?: continue
            val defaultDur = tfhdDefaultDuration ?: timing.defaultSampleDuration
            var ticks = 0L
            for (trun in children.filter { it.type == "trun" }) {
                ticks += parseTrunDurationTicks(data, trun, defaultDur) ?: 0L
            }
            if (ticks > 0L) {
                if (timing.trackId == preferred.trackId) {
                    matchedTicks = ticks
                    matchedTimescale = timing.timescale
                    break
                } else if (matchedTicks == null) {
                    matchedTicks = ticks
                    matchedTimescale = timing.timescale
                }
            }
        }
        val ticks = matchedTicks ?: return null
        if (matchedTimescale <= 0L) return null
        return ((ticks * 1000L) / matchedTimescale).coerceAtLeast(1L)
    }

    private fun parseTrackTimings(data: ByteArray, moov: Box): List<TrackTiming> {
        val children = parseBoxes(data, moov.payloadOffset, moov.end)
        val defaultDurations = mutableMapOf<Int, Long>()
        children.firstOrNull { it.type == "mvex" }?.let { mvex ->
            for (trex in parseBoxes(data, mvex.payloadOffset, mvex.end).filter { it.type == "trex" }) {
                val p = trex.payloadOffset
                if (p + 24 <= trex.end) {
                    val trackId = readU32(data, p + 4).toInt()
                    val defaultDur = readU32(data, p + 12)
                    defaultDurations[trackId] = defaultDur
                }
            }
        }
        val out = mutableListOf<TrackTiming>()
        for (trak in children.filter { it.type == "trak" }) {
            val trakChildren = parseBoxes(data, trak.payloadOffset, trak.end)
            val tkhd = trakChildren.firstOrNull { it.type == "tkhd" } ?: continue
            val trackId = parseTkhdTrackId(data, tkhd) ?: continue
            val mdia = trakChildren.firstOrNull { it.type == "mdia" } ?: continue
            val mdiaChildren = parseBoxes(data, mdia.payloadOffset, mdia.end)
            val mdhd = mdiaChildren.firstOrNull { it.type == "mdhd" } ?: continue
            val timescale = parseMdhdTimescale(data, mdhd) ?: continue
            val hdlr = mdiaChildren.firstOrNull { it.type == "hdlr" }
            val isVideo = hdlr != null && parseHdlrType(data, hdlr) == "vide"
            out += TrackTiming(
                trackId = trackId,
                isVideo = isVideo,
                timescale = timescale,
                defaultSampleDuration = defaultDurations[trackId] ?: 0L,
            )
        }
        return out
    }

    private fun parseTkhdTrackId(data: ByteArray, box: Box): Int? {
        val p = box.payloadOffset
        if (p + 4 > box.end) return null
        val version = data[p].toInt() and 0xff
        val offset = if (version == 1) p + 20 else p + 12
        if (offset + 4 > box.end) return null
        return readU32(data, offset).toInt()
    }

    private fun parseMdhdTimescale(data: ByteArray, box: Box): Long? {
        val p = box.payloadOffset
        if (p + 4 > box.end) return null
        val version = data[p].toInt() and 0xff
        val offset = if (version == 1) p + 20 else p + 12
        if (offset + 4 > box.end) return null
        return readU32(data, offset)
    }

    private fun parseHdlrType(data: ByteArray, box: Box): String? {
        val p = box.payloadOffset
        if (p + 12 > box.end) return null
        return String(data, p + 8, 4, Charsets.US_ASCII)
    }

    private fun parseTfhd(data: ByteArray, box: Box): Pair<Int, Long?>? {
        val p = box.payloadOffset
        if (p + 8 > box.end) return null
        val flags = ((data[p + 1].toInt() and 0xff) shl 16) or
            ((data[p + 2].toInt() and 0xff) shl 8) or
            (data[p + 3].toInt() and 0xff)
        val trackId = readU32(data, p + 4).toInt()
        var cursor = p + 8
        if (flags and 0x000001 != 0) cursor += 8 // base-data-offset
        if (flags and 0x000002 != 0) cursor += 4 // sample-description-index
        val defaultDuration = if (flags and 0x000008 != 0) {
            if (cursor + 4 > box.end) return null
            readU32(data, cursor)
        } else {
            null
        }
        return trackId to defaultDuration
    }

    private fun parseTrunDurationTicks(data: ByteArray, box: Box, defaultDuration: Long): Long? {
        val p = box.payloadOffset
        if (p + 8 > box.end) return null
        val flags = ((data[p + 1].toInt() and 0xff) shl 16) or
            ((data[p + 2].toInt() and 0xff) shl 8) or
            (data[p + 3].toInt() and 0xff)
        val sampleCount = readU32(data, p + 4).toInt()
        if (sampleCount <= 0) return 0L
        var cursor = p + 8
        if (flags and 0x000001 != 0) cursor += 4 // data-offset
        if (flags and 0x000004 != 0) cursor += 4 // first-sample-flags
        val hasDuration = flags and 0x000100 != 0
        val hasSize = flags and 0x000200 != 0
        val hasFlags = flags and 0x000400 != 0
        val hasCts = flags and 0x000800 != 0
        if (!hasDuration) {
            return sampleCount.toLong() * defaultDuration
        }
        var total = 0L
        for (s in 0 until sampleCount) {
            if (cursor + 4 > box.end) break
            total += readU32(data, cursor)
            cursor += 4
            if (hasSize) cursor += 4
            if (hasFlags) cursor += 4
            if (hasCts) cursor += 4
        }
        return total
    }

    private fun parseBoxes(data: ByteArray, start: Int, end: Int): List<Box> {
        val out = mutableListOf<Box>()
        var offset = start
        while (offset + 8 <= end) {
            val size32 = readU32(data, offset)
            val type = String(data, offset + 4, 4, Charsets.US_ASCII)
            val (headerSize, boxSize) = when (size32) {
                0L -> 8 to (end - offset)
                1L -> {
                    if (offset + 16 > end) break
                    val size64 = readU64(data, offset + 8)
                    if (size64 < 16L || size64 > Int.MAX_VALUE) break
                    16 to size64.toInt()
                }
                else -> {
                    if (size32 < 8L || size32 > Int.MAX_VALUE) break
                    8 to size32.toInt()
                }
            }
            if (boxSize < headerSize || offset + boxSize > end) break
            out += Box(type = type, offset = offset, headerSize = headerSize, size = boxSize)
            offset += boxSize
        }
        return out
    }

    private fun readU32(data: ByteArray, offset: Int): Long =
        ((data[offset].toLong() and 0xff) shl 24) or
            ((data[offset + 1].toLong() and 0xff) shl 16) or
            ((data[offset + 2].toLong() and 0xff) shl 8) or
            (data[offset + 3].toLong() and 0xff)

    private fun readU64(data: ByteArray, offset: Int): Long =
        (readU32(data, offset) shl 32) or readU32(data, offset + 4)
}
