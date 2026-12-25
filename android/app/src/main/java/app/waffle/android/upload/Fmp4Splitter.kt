package app.waffle.android.upload

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.RandomAccessFile
import org.json.JSONArray

// Bounded-memory ISO-BMFF (CMAF / fragmented MP4) splitter that validates
// spec/media.md compliance and writes the staging directory layout expected by
// core's UploadManager.PrepareSend:
//   init.mp4
//   seg-0.m4s .. seg-(n-1).m4s
//   durations.json  (JSON array of int64 ms per segment)
//
// Strict contract checks:
// - init.mp4 <= 200_000 bytes, contains ftyp + moov
// - video track sample entry is `hvc1` (HEVC); audio track (if present) is `mp4a`
// - 1..1000 segments, each <= 5_000_000 bytes
// - each segment starts with a video keyframe (when sample flags are present)
// - exact segment durations parsed from mdhd/trex/tfhd/trun in [1 ms, 60_000 ms]
//   (never silently clamped or replaced with a fallback duration)
object Fmp4Splitter {
    const val MAX_INIT_BYTES = 200_000
    const val MAX_SEGMENT_BYTES = 5_000_000
    const val MAX_MOOF_BYTES = 512 * 1024
    const val MAX_SEGMENTS = 1000
    const val MIN_SEGMENT_DURATION_MS = 1L
    const val MAX_SEGMENT_DURATION_MS = 60_000L
    const val MAX_FPS = 30L
    private const val COPY_BUFFER_BYTES = 64 * 1024

    // ISO-BMFF sample_flags bit 16: sample_is_non_sync_sample.
    private const val FLAG_SAMPLE_IS_NON_SYNC = 0x00010000L

    data class StagedSummary(
        val stagingDir: File,
        val initBytes: Int,
        val segmentCount: Int,
        val durationsMs: List<Long>,
    )

    data class StagedFmp4(
        val init: ByteArray,
        val segments: List<ByteArray>,
        val durationsMs: List<Long>,
    )

    /// Streams a fragmented MP4 file from disk into stagingDir with O(1) memory
    /// overhead (~64 KB copy buffer + init/moof metadata), never loading the
    /// whole recording into RAM.
    fun splitFileToStagingDir(fmp4File: File, stagingDir: File): StagedSummary {
        require(fmp4File.isFile && fmp4File.length() > 0L) { "empty fragmented MP4 file" }
        stagingDir.mkdirs()

        val initOut = ByteArrayOutputStream()
        var hasFtyp = false
        var moovBytes: ByteArray? = null
        var tracks: List<TrackInfo>? = null
        val durations = mutableListOf<Long>()
        var segmentCount = 0
        var totalVideoTicks = 0L
        var totalVideoSamples = 0L
        var videoTimescale = 0L

        RandomAccessFile(fmp4File, "r").use { raf ->
            val fileLen = raf.length()
            val topBoxes = scanTopLevelBoxes(raf, fileLen)
            require(topBoxes.isNotEmpty()) { "fragmented MP4 contains no valid boxes" }

            var i = 0
            while (i < topBoxes.size) {
                val box = topBoxes[i]
                when (box.type) {
                    "ftyp" -> {
                        require(initOut.size() + box.size <= MAX_INIT_BYTES) {
                            "init.mp4 exceeds $MAX_INIT_BYTES bytes"
                        }
                        hasFtyp = true
                        initOut.write(readRange(raf, box.offset, box.size.toInt()))
                        i++
                    }
                    "moov" -> {
                        require(initOut.size() + box.size <= MAX_INIT_BYTES) {
                            "init.mp4 exceeds $MAX_INIT_BYTES bytes"
                        }
                        val bytes = readRange(raf, box.offset, box.size.toInt())
                        moovBytes = bytes
                        tracks = validateAndParseMoov(bytes)
                        initOut.write(bytes)
                        i++
                    }
                    "styp", "sidx", "moof" -> {
                        val parsedTracks = requireNotNull(tracks) {
                            "fragment appeared before moov init box"
                        }
                        require(segmentCount < MAX_SEGMENTS) {
                            "segment count exceeds $MAX_SEGMENTS"
                        }
                        val fragBoxes = mutableListOf<FileBox>()
                        var moofBox: FileBox? = null
                        while (i < topBoxes.size && topBoxes[i].type in setOf("styp", "sidx", "moof")) {
                            val current = topBoxes[i]
                            fragBoxes += current
                            if (current.type == "moof") moofBox = current
                            i++
                            if (moofBox != null) break
                        }
                        val moof = requireNotNull(moofBox) { "fragment missing moof box" }
                        require(i < topBoxes.size && topBoxes[i].type == "mdat") {
                            "fragment moof must be followed by mdat"
                        }
                        val mdat = topBoxes[i]
                        fragBoxes += mdat
                        i++

                        val totalSegBytes = fragBoxes.sumOf { it.size }
                        require(totalSegBytes in 1L..MAX_SEGMENT_BYTES.toLong()) {
                            "segment $segmentCount size $totalSegBytes out of range [1, $MAX_SEGMENT_BYTES]"
                        }
                        require(moof.size <= MAX_MOOF_BYTES.toLong()) {
                            "segment $segmentCount moof exceeds $MAX_MOOF_BYTES bytes"
                        }
                        val moofData = readRange(raf, moof.offset, moof.size.toInt())
                        val metrics = validateAndParseMoofDurationMs(moofData, parsedTracks, segmentCount)
                        durations += metrics.durationMs
                        totalVideoTicks += metrics.videoTicks
                        totalVideoSamples += metrics.videoSamples
                        videoTimescale = metrics.videoTimescale

                        streamBoxesToAtomicFile(raf, fragBoxes, File(stagingDir, "seg-$segmentCount.m4s"))
                        segmentCount++
                    }
                    else -> i++
                }
            }
        }

        require(totalVideoSamples > 0L && totalVideoTicks > 0L && videoTimescale > 0L) {
            "fragmented MP4 has no video samples to verify frame rate"
        }
        // samples * timescale / totalTicks is the average video frame rate.
        // Keep it as integer arithmetic so an exact 30 fps is accepted.
        require(videoTimescale > 0L && totalVideoSamples * videoTimescale <= MAX_FPS * totalVideoTicks) {
            val derivedFps = totalVideoSamples.toDouble() * videoTimescale.toDouble() / totalVideoTicks.toDouble()
            "video frame rate ${derivedFps} fps exceeds $MAX_FPS fps limit"
        }

        val initBytes = initOut.toByteArray()
        require(hasFtyp && moovBytes != null && initBytes.isNotEmpty()) {
            "fragmented MP4 missing init (ftyp/moov)"
        }
        require(initBytes.size <= MAX_INIT_BYTES) {
            "init.mp4 exceeds $MAX_INIT_BYTES bytes (${initBytes.size})"
        }
        require(segmentCount in 1..MAX_SEGMENTS) {
            "segment count $segmentCount out of range [1, $MAX_SEGMENTS]"
        }

        writeAtomic(File(stagingDir, "init.mp4"), initBytes)
        val arr = JSONArray()
        durations.forEach { arr.put(it) }
        writeAtomic(File(stagingDir, "durations.json"), arr.toString().toByteArray(Charsets.UTF_8))

        return StagedSummary(
            stagingDir = stagingDir,
            initBytes = initBytes.size,
            segmentCount = segmentCount,
            durationsMs = durations,
        )
    }

    /// Convenience helper for small in-memory buffers (primarily unit tests).
    fun split(fmp4: ByteArray): StagedFmp4 {
        val tmpFile = File.createTempFile("sippy-split-", ".mp4")
        val tmpDir = File(tmpFile.parentFile, "sippy-split-dir-${System.nanoTime()}")
        return try {
            tmpFile.writeBytes(fmp4)
            val summary = splitFileToStagingDir(tmpFile, tmpDir)
            val init = File(tmpDir, "init.mp4").readBytes()
            val segments = (0 until summary.segmentCount).map { idx ->
                File(tmpDir, "seg-$idx.m4s").readBytes()
            }
            StagedFmp4(init = init, segments = segments, durationsMs = summary.durationsMs)
        } finally {
            tmpFile.delete()
            tmpDir.deleteRecursively()
        }
    }

    private data class FileBox(val type: String, val offset: Long, val headerSize: Int, val size: Long)

    private data class MemBox(val type: String, val offset: Int, val headerSize: Int, val size: Int) {
        val payloadOffset: Int get() = offset + headerSize
        val end: Int get() = offset + size
    }

    private data class SampleEntryInfo(val type: String)

    private data class TrackInfo(
        val trackId: Int,
        val handlerType: String,
        val timescale: Long,
        val defaultSampleDuration: Long,
        val sampleEntries: List<SampleEntryInfo>,
    ) {
        val isVideo: Boolean get() = handlerType == "vide"
        val isAudio: Boolean get() = handlerType == "soun"
    }

    private fun scanTopLevelBoxes(raf: RandomAccessFile, fileLen: Long): List<FileBox> {
        val out = mutableListOf<FileBox>()
        val header = ByteArray(16)
        var offset = 0L
        while (offset + 8L <= fileLen) {
            raf.seek(offset)
            raf.readFully(header, 0, 8)
            val size32 = readU32(header, 0)
            val type = String(header, 4, 4, Charsets.US_ASCII)
            val (headerSize, boxSize) = when (size32) {
                0L -> 8 to (fileLen - offset)
                1L -> {
                    require(offset + 16L <= fileLen) { "truncated 64-bit box header for $type" }
                    raf.readFully(header, 8, 8)
                    val size64 = readU64(header, 8)
                    require(size64 >= 16L) { "invalid 64-bit box size $size64 for $type" }
                    16 to size64
                }
                else -> {
                    require(size32 >= 8L) { "invalid box size $size32 for $type" }
                    8 to size32
                }
            }
            require(offset + boxSize <= fileLen) { "truncated box $type (size $boxSize exceeds file)" }
            out += FileBox(type = type, offset = offset, headerSize = headerSize, size = boxSize)
            offset += boxSize
        }
        require(offset == fileLen) { "trailing bytes at end of fragmented MP4" }
        return out
    }

    private fun validateAndParseMoov(moovData: ByteArray): List<TrackInfo> {
        val rootBoxes = parseMemBoxes(moovData, 0, moovData.size)
        val moov = rootBoxes.firstOrNull { it.type == "moov" }
            ?: throw IllegalArgumentException("missing moov box")
        val children = parseMemBoxes(moovData, moov.payloadOffset, moov.end)

        val defaultDurations = mutableMapOf<Int, Long>()
        children.firstOrNull { it.type == "mvex" }?.let { mvex ->
            for (trex in parseMemBoxes(moovData, mvex.payloadOffset, mvex.end).filter { it.type == "trex" }) {
                val p = trex.payloadOffset
                if (p + 24 <= trex.end) {
                    val trackId = readU32(moovData, p + 4).toInt()
                    defaultDurations[trackId] = readU32(moovData, p + 12)
                }
            }
        }

        val tracks = mutableListOf<TrackInfo>()
        for (trak in children.filter { it.type == "trak" }) {
            val trakChildren = parseMemBoxes(moovData, trak.payloadOffset, trak.end)
            val tkhd = trakChildren.firstOrNull { it.type == "tkhd" } ?: continue
            val trackId = parseTkhdTrackId(moovData, tkhd) ?: continue
            val mdia = trakChildren.firstOrNull { it.type == "mdia" } ?: continue
            val mdiaChildren = parseMemBoxes(moovData, mdia.payloadOffset, mdia.end)
            val mdhd = mdiaChildren.firstOrNull { it.type == "mdhd" } ?: continue
            val timescale = parseMdhdTimescale(moovData, mdhd) ?: continue
            val hdlr = mdiaChildren.firstOrNull { it.type == "hdlr" } ?: continue
            val handlerType = parseHdlrType(moovData, hdlr) ?: continue
            val sampleEntries = parseStsdSampleEntries(moovData, mdiaChildren, handlerType)
            tracks += TrackInfo(
                trackId = trackId,
                handlerType = handlerType,
                timescale = timescale,
                defaultSampleDuration = defaultDurations[trackId] ?: 0L,
                sampleEntries = sampleEntries,
            )
        }

        val videoTracks = tracks.filter { it.isVideo }
        require(videoTracks.isNotEmpty()) { "moov has no video track" }
        require(videoTracks.all { track -> track.sampleEntries.isNotEmpty() && track.sampleEntries.all { it.type == "hvc1" } }) {
            "video track must use HEVC hvc1 sample entry (found ${videoTracks.flatMap { it.sampleEntries }.map { it.type }})"
        }
        val audioTracks = tracks.filter { it.isAudio }
        require(audioTracks.all { track -> track.sampleEntries.isNotEmpty() && track.sampleEntries.all { it.type == "mp4a" } }) {
            "audio track must use AAC mp4a sample entry (found ${audioTracks.flatMap { it.sampleEntries }.map { it.type }})"
        }
        return tracks
    }

    private fun parseStsdSampleEntries(
        data: ByteArray,
        mdiaChildren: List<MemBox>,
        handlerType: String,
    ): List<SampleEntryInfo> {
        val minf = mdiaChildren.firstOrNull { it.type == "minf" } ?: return emptyList()
        val stbl = parseMemBoxes(data, minf.payloadOffset, minf.end).firstOrNull { it.type == "stbl" }
            ?: return emptyList()
        val stsd = parseMemBoxes(data, stbl.payloadOffset, stbl.end).firstOrNull { it.type == "stsd" }
            ?: return emptyList()
        val p = stsd.payloadOffset
        if (p + 8 > stsd.end) return emptyList()
        val entryCount = readU32(data, p + 4).toInt().coerceAtMost(16)
        val entries = parseMemBoxes(data, p + 8, stsd.end).take(entryCount)
        return entries.map { entry ->
            when {
                handlerType == "vide" && entry.type == "hvc1" -> {
                    val childStart = entry.payloadOffset + 78
                    require(childStart <= entry.end) { "hvc1 sample entry is truncated" }
                    val children = parseMemBoxes(data, childStart, entry.end)
                    val hvcC = children.firstOrNull { it.type == "hvcC" }
                        ?: throw IllegalArgumentException("hvc1 sample entry is missing hvcC codec configuration")
                    val config = data.copyOfRange(hvcC.payloadOffset, hvcC.end)
                    CodecContract.requireHevcMainHvcC(config)
                    SampleEntryInfo(entry.type)
                }
                handlerType == "soun" && entry.type == "mp4a" -> {
                    val payload = entry.payloadOffset
                    require(payload + 10 <= entry.end) { "mp4a sample entry is truncated" }
                    val version = readU16(data, payload + 8)
                    val headerSize = when (version) {
                        0 -> 28
                        1 -> 44
                        2 -> 64
                        else -> throw IllegalArgumentException("unsupported mp4a sample entry version $version")
                    }
                    val childStart = payload + headerSize
                    require(childStart <= entry.end) { "mp4a sample entry is truncated" }
                    val children = parseMemBoxes(data, childStart, entry.end)
                    val esds = children.firstOrNull { it.type == "esds" }
                        ?: throw IllegalArgumentException("mp4a sample entry is missing esds audio configuration")
                    CodecContract.requireAacLcEsds(data.copyOfRange(esds.payloadOffset, esds.end))
                    SampleEntryInfo(entry.type)
                }
                else -> SampleEntryInfo(entry.type)
            }
        }
    }

    private data class SegmentMetrics(
        val durationMs: Long,
        val videoTicks: Long,
        val videoSamples: Long,
        val videoTimescale: Long,
    )

    private fun validateAndParseMoofDurationMs(
        moofData: ByteArray,
        tracks: List<TrackInfo>,
        segmentIndex: Int,
    ): SegmentMetrics {
        val moof = parseMemBoxes(moofData, 0, moofData.size).firstOrNull { it.type == "moof" }
            ?: throw IllegalArgumentException("segment $segmentIndex missing moof")
        val videoTrack = tracks.first { it.isVideo }
        val trafs = parseMemBoxes(moofData, moof.payloadOffset, moof.end).filter { it.type == "traf" }

        var foundVideoTraf = false
        var totalVideoTicks = 0L
        var totalVideoSamples = 0L
        for (traf in trafs) {
            val children = parseMemBoxes(moofData, traf.payloadOffset, traf.end)
            val tfhd = children.firstOrNull { it.type == "tfhd" } ?: continue
            val parsedTfhd = parseTfhd(moofData, tfhd) ?: continue
            if (parsedTfhd.trackId != videoTrack.trackId) continue
            foundVideoTraf = true

            val defaultDuration = parsedTfhd.defaultSampleDuration ?: videoTrack.defaultSampleDuration
            val fragmentDefaultFlags = parsedTfhd.defaultSampleFlags
            val truns = children.filter { it.type == "trun" }
            require(truns.isNotEmpty()) { "segment $segmentIndex video traf has no trun box" }

            var checkedFirstSample = false
            for (trun in truns) {
                val parsed = parseTrun(moofData, trun, defaultDuration, fragmentDefaultFlags)
                if (!checkedFirstSample && parsed.sampleCount > 0) {
                    val firstFlags = parsed.firstSampleFlags
                        ?: throw IllegalArgumentException(
                            "segment $segmentIndex cannot prove the first video sample is a keyframe (missing sample flags)",
                        )
                    require((firstFlags and FLAG_SAMPLE_IS_NON_SYNC) == 0L) {
                        "segment $segmentIndex does not start on a video keyframe"
                    }
                    checkedFirstSample = true
                }
                totalVideoTicks += parsed.totalDurationTicks
                totalVideoSamples += parsed.sampleCount.toLong()
            }
            require(checkedFirstSample) { "segment $segmentIndex video traf has no video samples" }
        }

        require(foundVideoTraf) { "segment $segmentIndex has no video track fragment" }
        require(videoTrack.timescale > 0L) { "invalid video timescale ${videoTrack.timescale}" }
        require(totalVideoTicks > 0L) { "segment $segmentIndex has non-positive duration ticks" }
        val durationMs = (totalVideoTicks * 1000L + videoTrack.timescale / 2L) / videoTrack.timescale
        require(durationMs in MIN_SEGMENT_DURATION_MS..MAX_SEGMENT_DURATION_MS) {
            "segment $segmentIndex duration ${durationMs}ms out of range [$MIN_SEGMENT_DURATION_MS, $MAX_SEGMENT_DURATION_MS]"
        }
        return SegmentMetrics(
            durationMs = durationMs,
            videoTicks = totalVideoTicks,
            videoSamples = totalVideoSamples,
            videoTimescale = videoTrack.timescale,
        )
    }

    private data class ParsedTfhd(
        val trackId: Int,
        val defaultSampleDuration: Long?,
        val defaultSampleFlags: Long?,
    )

    private data class ParsedTrun(
        val sampleCount: Int,
        val totalDurationTicks: Long,
        val firstSampleFlags: Long?,
    )

    private fun parseTkhdTrackId(data: ByteArray, box: MemBox): Int? {
        val p = box.payloadOffset
        if (p + 4 > box.end) return null
        val version = data[p].toInt() and 0xff
        val offset = if (version == 1) p + 20 else p + 12
        if (offset + 4 > box.end) return null
        return readU32(data, offset).toInt()
    }

    private fun parseMdhdTimescale(data: ByteArray, box: MemBox): Long? {
        val p = box.payloadOffset
        if (p + 4 > box.end) return null
        val version = data[p].toInt() and 0xff
        val offset = if (version == 1) p + 20 else p + 12
        if (offset + 4 > box.end) return null
        return readU32(data, offset)
    }

    private fun parseHdlrType(data: ByteArray, box: MemBox): String? {
        val p = box.payloadOffset
        if (p + 12 > box.end) return null
        return String(data, p + 8, 4, Charsets.US_ASCII)
    }

    private fun parseTfhd(data: ByteArray, box: MemBox): ParsedTfhd? {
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
            readU32(data, cursor).also { cursor += 4 }
        } else {
            null
        }
        if (flags and 0x000010 != 0) cursor += 4 // default-sample-size
        val defaultFlags = if (flags and 0x000020 != 0) {
            if (cursor + 4 > box.end) return null
            readU32(data, cursor)
        } else {
            null
        }
        return ParsedTfhd(trackId, defaultDuration, defaultFlags)
    }

    private fun parseTrun(
        data: ByteArray,
        box: MemBox,
        defaultDuration: Long,
        fragmentDefaultFlags: Long?,
    ): ParsedTrun {
        val p = box.payloadOffset
        require(p + 8 <= box.end) { "truncated trun box" }
        val flags = ((data[p + 1].toInt() and 0xff) shl 16) or
            ((data[p + 2].toInt() and 0xff) shl 8) or
            (data[p + 3].toInt() and 0xff)
        val sampleCount = readU32(data, p + 4).toInt()
        require(sampleCount >= 0) { "invalid trun sample count" }
        var cursor = p + 8
        if (flags and 0x000001 != 0) cursor += 4 // data-offset
        val explicitFirstFlags = if (flags and 0x000004 != 0) {
            require(cursor + 4 <= box.end) { "truncated trun first-sample-flags" }
            readU32(data, cursor).also { cursor += 4 }
        } else {
            null
        }
        val hasDuration = flags and 0x000100 != 0
        val hasSize = flags and 0x000200 != 0
        val hasFlags = flags and 0x000400 != 0
        val hasCts = flags and 0x000800 != 0

        if (!hasDuration && !hasFlags) {
            val firstFlags = explicitFirstFlags ?: fragmentDefaultFlags
            return ParsedTrun(
                sampleCount = sampleCount,
                totalDurationTicks = sampleCount.toLong() * defaultDuration,
                firstSampleFlags = firstFlags,
            )
        }

        var totalTicks = 0L
        var firstFlags: Long? = explicitFirstFlags
        for (s in 0 until sampleCount) {
            val dur = if (hasDuration) {
                require(cursor + 4 <= box.end) { "truncated trun sample duration" }
                readU32(data, cursor).also { cursor += 4 }
            } else {
                defaultDuration
            }
            totalTicks += dur
            if (hasSize) {
                require(cursor + 4 <= box.end) { "truncated trun sample size" }
                cursor += 4
            }
            if (hasFlags) {
                require(cursor + 4 <= box.end) { "truncated trun sample flags" }
                val sampleFlags = readU32(data, cursor)
                cursor += 4
                if (s == 0 && firstFlags == null) firstFlags = sampleFlags
            }
            if (hasCts) {
                require(cursor + 4 <= box.end) { "truncated trun sample cts" }
                cursor += 4
            }
        }
        if (firstFlags == null) firstFlags = fragmentDefaultFlags
        return ParsedTrun(
            sampleCount = sampleCount,
            totalDurationTicks = totalTicks,
            firstSampleFlags = firstFlags,
        )
    }

    private fun parseMemBoxes(data: ByteArray, start: Int, end: Int): List<MemBox> {
        val out = mutableListOf<MemBox>()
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
            out += MemBox(type = type, offset = offset, headerSize = headerSize, size = boxSize)
            offset += boxSize
        }
        return out
    }

    private fun readRange(raf: RandomAccessFile, offset: Long, length: Int): ByteArray {
        val buf = ByteArray(length)
        raf.seek(offset)
        raf.readFully(buf)
        return buf
    }

    private fun streamBoxesToAtomicFile(raf: RandomAccessFile, boxes: List<FileBox>, target: File) {
        val tmp = File(target.parentFile, "${target.name}.tmp")
        val copyBuf = ByteArray(COPY_BUFFER_BYTES)
        FileOutputStream(tmp).use { out ->
            for (box in boxes) {
                raf.seek(box.offset)
                var remaining = box.size
                while (remaining > 0L) {
                    val toRead = minOf(remaining, copyBuf.size.toLong()).toInt()
                    raf.readFully(copyBuf, 0, toRead)
                    out.write(copyBuf, 0, toRead)
                    remaining -= toRead
                }
            }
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

    private fun readU16(data: ByteArray, offset: Int): Int =
        ((data[offset].toInt() and 0xff) shl 8) or (data[offset + 1].toInt() and 0xff)

    private fun readU32(data: ByteArray, offset: Int): Long =
        ((data[offset].toLong() and 0xff) shl 24) or
            ((data[offset + 1].toLong() and 0xff) shl 16) or
            ((data[offset + 2].toLong() and 0xff) shl 8) or
            (data[offset + 3].toLong() and 0xff)

    private fun readU64(data: ByteArray, offset: Int): Long =
        (readU32(data, offset) shl 32) or readU32(data, offset + 4)
}
