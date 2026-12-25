package app.waffle.android.upload

import android.content.res.AssetManager
import androidx.test.ext.junit.runners.AndroidJUnit4
import androidx.test.platform.app.InstrumentationRegistry
import java.io.File
import java.io.FileOutputStream
import java.util.UUID
import kotlinx.coroutines.runBlocking
import org.json.JSONArray
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

// Runs the real MediaExtractor -> Media3 FragmentedMp4Muxer -> Fmp4Splitter
// staging path on an Android device/emulator with real HEVC/AAC fixtures.
@RunWith(AndroidJUnit4::class)
class MediaStagingInstrumentedTest {
    private val testContext = InstrumentationRegistry.getInstrumentation().context
    private val targetContext = InstrumentationRegistry.getInstrumentation().targetContext

    @Test
    fun stagesRealHevcMainAacLcRecordingEndToEnd() = runBlocking {
        val input = copyAsset(testContext.assets, "fixtures/stage-main-lc-30.mp4")
        val stagingDir = File(targetContext.cacheDir.apply { mkdirs() }, "staging-${UUID.randomUUID()}")
        try {
            val result = MediaStaging.stageToFmp4(input, stagingDir).getOrThrow()
            assertEquals(stagingDir, result.stagingDir)
            assertEquals(320L, result.aspectWidth)
            assertEquals(180L, result.aspectHeight)
            assertTrue(result.segmentCount >= 1)
            val init = File(stagingDir, "init.mp4").readBytes()
            assertTrue(init.size > 8)
            assertEquals("ftyp", String(init, 4, 4, Charsets.US_ASCII))
            assertTrue(File(stagingDir, "seg-0.m4s").isFile)
            val durations = JSONArray(File(stagingDir, "durations.json").readText())
            assertEquals(result.segmentCount, durations.length())
            assertTrue(durations.getLong(0) > 0L)
        } finally {
            input.delete()
            stagingDir.deleteRecursively()
        }
    }

    @Test
    fun rejectsHevcMain10Recording() = runBlocking {
        val input = copyAsset(testContext.assets, "fixtures/stage-main10-lc-30.mp4")
        val stagingDir = File(targetContext.cacheDir.apply { mkdirs() }, "staging-${UUID.randomUUID()}")
        try {
            val error = MediaStaging.stageToFmp4(input, stagingDir).exceptionOrNull()
            assertTrue(
                "expected HEVC Main profile rejection, got $error",
                error is IllegalArgumentException && error.message.orEmpty().contains("Main profile"),
            )
        } finally {
            input.delete()
            stagingDir.deleteRecursively()
        }
    }

    @Test
    fun rejectsOver30FpsRecording() = runBlocking {
        val input = copyAsset(testContext.assets, "fixtures/stage-main-lc-60.mp4")
        val stagingDir = File(targetContext.cacheDir.apply { mkdirs() }, "staging-${UUID.randomUUID()}")
        try {
            val error = MediaStaging.stageToFmp4(input, stagingDir).exceptionOrNull()
            assertTrue(
                "expected frame rate rejection, got $error",
                error is IllegalArgumentException && error.message.orEmpty().contains("frame rate"),
            )
        } finally {
            input.delete()
            stagingDir.deleteRecursively()
        }
    }

    @Test
    fun rejectsH264Recording() = runBlocking {
        val input = copyAsset(targetContext.assets, "anna.mp4")
        val stagingDir = File(targetContext.cacheDir.apply { mkdirs() }, "staging-${UUID.randomUUID()}")
        try {
            val error = MediaStaging.stageToFmp4(input, stagingDir).exceptionOrNull()
            assertTrue(
                "expected HEVC codec rejection, got $error",
                error is IllegalArgumentException && error.message.orEmpty().contains("HEVC"),
            )
        } finally {
            input.delete()
            stagingDir.deleteRecursively()
        }
    }

    private fun copyAsset(assets: AssetManager, name: String): File {
        val dir = targetContext.cacheDir.apply { mkdirs() }
        val out = File(dir, "${UUID.randomUUID()}-${name.substringAfterLast('/')}")
        assets.open(name).use { input ->
            FileOutputStream(out).use { output -> input.copyTo(output) }
        }
        return out
    }
}
