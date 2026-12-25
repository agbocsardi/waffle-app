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
    fun splitsInitAndFragmentsWithExactDurations() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000)
        // 180 samples * 3000 ticks / 90000 = 6000 ms
        val moof0 = buildMoof(trackId = 1, sampleDurations = List(180) { 3_000 })
        val mdat0 = box("mdat", ByteArray(64) { 0x11 })
        // 90 samples * 3000 ticks / 90000 = 3000 ms
        val moof1 = buildMoof(trackId = 1, sampleDurations = List(90) { 3_000 })
        val mdat1 = box("mdat", ByteArray(48) { 0x22 })

        val stream = concat(ftyp, moov, moof0, mdat0, moof1, mdat1)
        val staged = Fmp4Splitter.split(stream)

        assertArrayEquals(concat(ftyp, moov), staged.init)
        assertEquals(2, staged.segments.size)
        assertArrayEquals(concat(moof0, mdat0), staged.segments[0])
        assertArrayEquals(concat(moof1, mdat1), staged.segments[1])
        assertEquals(listOf(6_000L, 3_000L), staged.durationsMs)

        val dir = File(System.getProperty("java.io.tmpdir"), "sippy-fmp4-${UUID.randomUUID()}")
        try {
            Fmp4Splitter.writeStagingDir(staged, dir)
            assertTrue(File(dir, "init.mp4").isFile)
            assertTrue(File(dir, "seg-0.m4s").isFile)
            assertTrue(File(dir, "seg-1.m4s").isFile)
            val durations = JSONArray(File(dir, "durations.json").readText())
            assertEquals(2, durations.length())
            assertEquals(6_000L, durations.getLong(0))
            assertEquals(3_000L, durations.getLong(1))
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun rejectsMissingMdatAfterMoof() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000)
        val moof0 = buildMoof(trackId = 1, sampleDurations = listOf(3_000))
        assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov, moof0))
        }
    }

    @Test
    fun rejectsStreamWithoutFragments() {
        val ftyp = box("ftyp", "isom".toByteArray())
        val moov = buildMoov(trackId = 1, timescale = 90_000, defaultSampleDuration = 3_000)
        assertThrows(IllegalArgumentException::class.java) {
            Fmp4Splitter.split(concat(ftyp, moov))
        }
    }

    private fun buildMoov(trackId: Int, timescale: Int, defaultSampleDuration: Int): ByteArray {
        val tkhdPayload = ByteBuffer.allocate(24).apply {
            putInt(0) // version 0 + flags
            putInt(0) // creation
            putInt(0) // modification
            putInt(trackId)
            putInt(0)
            putInt(0)
        }.array()
        val mdhdPayload = ByteBuffer.allocate(24).apply {
            putInt(0) // version 0 + flags
            putInt(0) // creation
            putInt(0) // modification
            putInt(timescale)
            putInt(0)
            putInt(0)
        }.array()
        val hdlrPayload = ByteBuffer.allocate(16).apply {
            putInt(0) // version + flags
            putInt(0) // pre_defined
            put("vide".toByteArray(Charsets.US_ASCII))
            putInt(0)
        }.array()
        val mdia = box("mdia", concat(box("mdhd", mdhdPayload), box("hdlr", hdlrPayload)))
        val trak = box("trak", concat(box("tkhd", tkhdPayload), mdia))
        val trexPayload = ByteBuffer.allocate(24).apply {
            putInt(0) // version + flags
            putInt(trackId)
            putInt(1) // default_sample_description_index
            putInt(defaultSampleDuration)
            putInt(0)
            putInt(0)
        }.array()
        val mvex = box("mvex", box("trex", trexPayload))
        return box("moov", concat(trak, mvex))
    }

    private fun buildMoof(trackId: Int, sampleDurations: List<Int>): ByteArray {
        val tfhdPayload = ByteBuffer.allocate(8).apply {
            putInt(0) // version 0 + flags 0
            putInt(trackId)
        }.array()
        val trunPayload = ByteBuffer.allocate(8 + sampleDurations.size * 4).apply {
            putInt(0x000100) // flags: sample-duration-present
            putInt(sampleDurations.size)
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
