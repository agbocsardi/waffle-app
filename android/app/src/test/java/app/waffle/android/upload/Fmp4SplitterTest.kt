package app.waffle.android.upload

import java.io.ByteArrayOutputStream
import java.io.File
import java.nio.ByteBuffer
import java.util.UUID
import org.json.JSONArray
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class Fmp4SplitterTest {
    @Test
    fun streamsInitAndFragmentsWithExactDurationsAndHvc1Compliance() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(
            trackId = 1,
            timescale = 90_000,
            defaultSampleDuration = 3_000,
            videoSampleEntry = "hvc1",
            audioSampleEntry = "mp4a",
        )
        // 180 samples * 3000 ticks / 90000 = 6000 ms, first sample sync (flags = 0x02000000)
        val moof0 = buildMoof(trackId = 1, sampleDurations = List(180) { 3_000 }, firstSampleFlags = 0x02000000)
        val mdat0 = box("mdat", ByteArray(64) { 0x11 })
        // 90 samples * 3000 ticks / 90000 = 3000 ms
        val moof1 = buildMoof(trackId = 1, sampleDurations = List(90) { 3_000 }, firstSampleFlags = 0x02000000)
        val mdat1 = box("mdat", ByteArray(48) { 0x22 })

        val stream = concat(ftyp, moov, moof0, mdat0, moof1, mdat1)
        val tmpFile = File.createTempFile("sippy-fmp4-", ".mp4")
        val dir = File(System.getProperty("java.io.tmpdir"), "sippy-fmp4-dir-${UUID.randomUUID()}")
        try {
            tmpFile.writeBytes(stream)
            val summary = Fmp4Splitter.splitFileToStagingDir(tmpFile, dir)
            assertEquals(2, summary.segmentCount)
            assertEquals(listOf(6_000L, 3_000L), summary.durationsMs)

            assertArrayEquals(concat(ftyp, moov), File(dir, "init.mp4").readBytes())
            assertArrayEquals(concat(moof0, mdat0), File(dir, "seg-0.m4s").readBytes())
            assertArrayEquals(concat(moof1, mdat1), File(dir, "seg-1.m4s").readBytes())
            val durations = JSONArray(File(dir, "durations.json").readText())
            assertEquals(2, durations.length())
            assertEquals(6_000L, durations.getLong(0))
            assertEquals(3_000L, durations.getLong(1))
        } finally {
            tmpFile.delete()
            dir.deleteRecursively()
        }
    }

    @Test
    fun rejectsNonHvc1VideoCodec() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000, videoSampleEntry = "avc1")
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000))
        val mdat0 = box("mdat", ByteArray(16))
        val ex = assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0, mdat0))
        }
        assertTrue(ex.message.orEmpty().contains("hvc1"))
    }

    @Test
    fun rejectsNonMp4aAudioCodec() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(
            trackId = 1,
            timescale = 90_000,
            defaultSampleDuration = 3_000,
            videoSampleEntry = "hvc1",
            audioSampleEntry = "Opus",
        )
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000))
        val mdat0 = box("mdat", ByteArray(16))
        val ex = assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0, mdat0))
        }
        assertTrue(ex.message.orEmpty().contains("mp4a"))
    }

    @Test
    fun rejectsFragmentNotStartingOnKeyframe() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000, videoSampleEntry = "hvc1")
        // sample_is_non_sync_sample bit 0x00010000 set
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000), firstSampleFlags = 0x01010000)
        val mdat0 = box("mdat", ByteArray(16))
        val ex = assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0, mdat0))
        }
        assertTrue(ex.message.orEmpty().contains("keyframe"))
    }

    @Test
    fun rejectsOutOfRangeDurationInsteadOfClamping() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 1_000, defaultSampleDuration = 65_000, videoSampleEntry = "hvc1")
        // 65 seconds exceeds spec's 60s max segment duration
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(65_000))
        val mdat0 = box("mdat", ByteArray(16))
        val ex = assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0, mdat0))
        }
        assertTrue(ex.message.orEmpty().contains("duration"))
    }

    @Test
    fun rejectsMissingMdatAfterMoof() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000, videoSampleEntry = "hvc1")
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000))
        assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0))
        }
    }

    @Test
    fun rejectsMissingFtypBox() {
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000, videoSampleEntry = "hvc1")
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000))
        val mdat0 = box("mdat", ByteArray(16))
        assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(moov, moof0, mdat0))
        }
    }

    @Test
    fun rejectsStreamWithoutFragments() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000, videoSampleEntry = "hvc1")
        assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov))
        }
    }

    private fun buildMoov(
        trackId: Int,
        timescale: Int,
        defaultSampleDuration: Int,
        videoSampleEntry: String = "hvc1",
        audioSampleEntry: String? = null,
    ): ByteArray {
        val videoTrak = buildTrak(trackId, timescale, "vide", videoSampleEntry)
        val trexList = mutableListOf(buildTrex(trackId, defaultSampleDuration))
        val traks = mutableListOf(videoTrak)
        if (audioSampleEntry != null) {
            traks += buildTrak(trackId + 1, 48_000, "soun", audioSampleEntry)
            trexList += buildTrex(trackId + 1, 1024)
        }
        val mvex = box("mvex", concat(*trexList.toTypedArray()))
        return box("moov", concat(*(traks + mvex).toTypedArray()))
    }

    private fun buildTrak(trackId: Int, timescale: Int, handler: String, sampleEntry: String): ByteArray {
        val tkhdPayload = ByteBuffer.allocate(24).apply {
            putInt(0); putInt(0); putInt(0); putInt(trackId); putInt(0); putInt(0)
        }.array()
        val mdhdPayload = ByteBuffer.allocate(24).apply {
            putInt(0); putInt(0); putInt(0); putInt(timescale); putInt(0); putInt(0)
        }.array()
        val hdlrPayload = ByteBuffer.allocate(16).apply {
            putInt(0); putInt(0); put(handler.toByteArray(Charsets.US_ASCII)); putInt(0)
        }.array()
        val sampleEntryBox = box(sampleEntry, ByteArray(16))
        val stsdPayload = concat(
            ByteBuffer.allocate(8).apply { putInt(0); putInt(1) }.array(),
            sampleEntryBox,
        )
        val stbl = box("stbl", box("stsd", stsdPayload))
        val minf = box("minf", stbl)
        val mdia = box("mdia", concat(box("mdhd", mdhdPayload), box("hdlr", hdlrPayload), minf))
        return box("trak", concat(box("tkhd", tkhdPayload), mdia))
    }

    private fun buildTrex(trackId: Int, defaultSampleDuration: Int): ByteArray {
        val trexPayload = ByteBuffer.allocate(24).apply {
            putInt(0); putInt(trackId); putInt(1); putInt(defaultSampleDuration); putInt(0); putInt(0)
        }.array()
        return box("trex", trexPayload)
    }

    private fun buildMoof(
        trackId: Int,
        sampleDurations: List<Int>,
        firstSampleFlags: Int? = null,
    ): ByteArray {
        val tfhdPayload = ByteBuffer.allocate(8).apply {
            putInt(0)
            putInt(trackId)
        }.array()
        val hasFirstFlags = firstSampleFlags != null
        val trunFlags = 0x000100 or (if (hasFirstFlags) 0x000004 else 0)
        val trunPayload = ByteBuffer.allocate(8 + (if (hasFirstFlags) 4 else 0) + sampleDurations.size * 4).apply {
            putInt(trunFlags)
            putInt(sampleDurations.size)
            if (firstSampleFlags != null) putInt(firstSampleFlags)
            sampleDurations.forEach { putInt(it) }
        }.array()
        val traf = box("traf", concat(box("tfhd", tfhdPayload), box("trun", trunPayload)))
        return box("moof", traf)
    }

    private fun box(type: String, payload: ByteArray): ByteArray {
        val out = ByteBuffer.allocate(8 + payload.size)
        out.putInt(8 + payload.size)
        out.put(type.toByteArray(Charsets.US_ASCII))
        out.put(payload)
        return out.array()
    }

    private fun concat(vararg chunks: ByteArray): ByteArray = ByteArrayOutputStream().apply {
        chunks.forEach { write(it) }
    }.toByteArray()
}
