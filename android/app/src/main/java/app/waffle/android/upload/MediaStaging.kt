package app.waffle.android.upload

import android.media.MediaExtractor
import android.media.MediaFormat
import androidx.media3.common.C
import androidx.media3.common.Format
import androidx.media3.muxer.BufferInfo
import androidx.media3.muxer.FragmentedMp4Muxer
import java.io.File
import java.io.FileOutputStream
import java.nio.ByteBuffer
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

// MediaStaging turns a recorded MP4 file into a spec/media.md-compliant CMAF
// staging directory (init.mp4, seg-0.m4s.., durations.json) for core's
// UploadManager.PrepareSend using bounded disk streaming (never holding the
// whole recording in RAM).
//
// Enforces:
// - HEVC video (video/hevc, hvc1 tag verified by Fmp4Splitter)
// - AAC audio when present (audio/mp4a-latm, mp4a tag verified by Fmp4Splitter)
// - Resolution <= 720p (long side <= 1280, short side <= 720), aspect preserved
// - Frame rate <= 30 fps when declared in track metadata
object MediaStaging {
    private const val FRAGMENT_DURATION_MS = 6_000L
    private const val MAX_LONG_SIDE = 1280
    private const val MAX_SHORT_SIDE = 720
    private const val MAX_FRAME_RATE = 30
    private const val MAX_SAMPLE_BUFFER_BYTES = 2 * 1024 * 1024

    data class StagedResult(
        val stagingDir: File,
        val aspectWidth: Long,
        val aspectHeight: Long,
        val segmentCount: Int,
    )

    suspend fun stageToFmp4(
        inputFile: File,
        stagingDir: File,
        fallbackAspectWidth: Long = 0L,
        fallbackAspectHeight: Long = 0L,
    ): Result<StagedResult> = withContext(Dispatchers.IO) {
        val tempMuxed = File(
            stagingDir.parentFile ?: inputFile.parentFile,
            ".mux-${stagingDir.name}.mp4",
        )
        runCatching {
            require(inputFile.isFile && inputFile.length() > 0L) {
                "Recorded video file is missing or empty."
            }
            val extractor = MediaExtractor()
            try {
                extractor.setDataSource(inputFile.absolutePath)
                var videoTrackIdx = -1
                var audioTrackIdx = -1
                var videoFormat: MediaFormat? = null
                var audioFormat: MediaFormat? = null

                for (i in 0 until extractor.trackCount) {
                    val fmt = extractor.getTrackFormat(i)
                    val mime = fmt.getString(MediaFormat.KEY_MIME).orEmpty()
                    if (videoTrackIdx < 0 && mime.startsWith("video/")) {
                        videoTrackIdx = i
                        videoFormat = fmt
                    } else if (audioTrackIdx < 0 && mime.startsWith("audio/")) {
                        audioTrackIdx = i
                        audioFormat = fmt
                    }
                }
                require(videoTrackIdx >= 0 && videoFormat != null) {
                    "Recorded file has no video track."
                }

                val videoMime = videoFormat.getString(MediaFormat.KEY_MIME).orEmpty()
                require(videoMime == MediaFormat.MIMETYPE_VIDEO_HEVC) {
                    "Sippy requires HEVC video (got $videoMime). This device's encoder fell back to an unsupported codec."
                }
                if (audioFormat != null) {
                    val audioMime = audioFormat.getString(MediaFormat.KEY_MIME).orEmpty()
                    require(audioMime == MediaFormat.MIMETYPE_AUDIO_AAC) {
                        "Sippy requires AAC audio (got $audioMime)."
                    }
                }

                val frameRate = videoFormat.getFrameRateOrZero()
                if (frameRate > 0f) {
                    require(frameRate <= MAX_FRAME_RATE.toFloat()) {
                        "Video frame rate $frameRate fps exceeds $MAX_FRAME_RATE fps limit."
                    }
                }

                val rawWidth = videoFormat.getIntegerOrDefault(MediaFormat.KEY_WIDTH, fallbackAspectWidth.toInt())
                val rawHeight = videoFormat.getIntegerOrDefault(MediaFormat.KEY_HEIGHT, fallbackAspectHeight.toInt())
                val rotation = videoFormat.getIntegerOrDefault(MediaFormat.KEY_ROTATION, 0)
                val (displayW, displayH) = if (rotation == 90 || rotation == 270) {
                    rawHeight to rawWidth
                } else {
                    rawWidth to rawHeight
                }
                val longSide = maxOf(displayW, displayH)
                val shortSide = minOf(displayW, displayH)
                require(longSide > 0 && shortSide > 0) {
                    "Recorded video has invalid dimensions ${displayW}x${displayH}."
                }
                require(longSide <= MAX_LONG_SIDE && shortSide <= MAX_SHORT_SIDE) {
                    "Video resolution ${displayW}x${displayH} exceeds 720p limit."
                }

                tempMuxed.parentFile?.mkdirs()
                FileOutputStream(tempMuxed).use { fos ->
                    val muxer = FragmentedMp4Muxer.Builder(fos.channel)
                        .setFragmentDurationMs(FRAGMENT_DURATION_MS)
                        .build()

                    val trackMap = mutableMapOf<Int, Int>()
                    try {
                        trackMap[videoTrackIdx] = muxer.addTrack(toMedia3Format(videoFormat, rotation))
                        extractor.selectTrack(videoTrackIdx)
                        if (audioTrackIdx >= 0 && audioFormat != null) {
                            trackMap[audioTrackIdx] = muxer.addTrack(toMedia3Format(audioFormat, 0))
                            extractor.selectTrack(audioTrackIdx)
                        }

                        val buffer = ByteBuffer.allocate(MAX_SAMPLE_BUFFER_BYTES)
                        while (true) {
                            val srcTrack = extractor.sampleTrackIndex
                            if (srcTrack < 0) break
                            val dstTrack = trackMap[srcTrack]
                            if (dstTrack == null) {
                                extractor.advance()
                                continue
                            }
                            buffer.clear()
                            val sampleSize = extractor.readSampleData(buffer, 0)
                            if (sampleSize < 0) break
                            val ptsUs = extractor.sampleTime.coerceAtLeast(0L)
                            val extractorFlags = extractor.sampleFlags
                            var media3Flags = 0
                            if (extractorFlags and MediaExtractor.SAMPLE_FLAG_SYNC != 0) {
                                media3Flags = media3Flags or C.BUFFER_FLAG_KEY_FRAME
                            }
                            buffer.position(0)
                            buffer.limit(sampleSize)
                            val info = BufferInfo(ptsUs, sampleSize, media3Flags)
                            muxer.writeSampleData(dstTrack, buffer, info)
                            extractor.advance()
                        }
                    } finally {
                        // FragmentedMp4Muxer.close() flushes and closes the
                        // FileChannel/fd owned by fos, so do not call fd.sync()
                        // afterward (which throws SyncFailedException).
                        muxer.close()
                    }
                }

                stagingDir.deleteRecursively()
                val summary = Fmp4Splitter.splitFileToStagingDir(tempMuxed, stagingDir)
                StagedResult(
                    stagingDir = stagingDir,
                    aspectWidth = displayW.toLong(),
                    aspectHeight = displayH.toLong(),
                    segmentCount = summary.segmentCount,
                )
            } finally {
                extractor.release()
                tempMuxed.delete()
            }
        }.onFailure {
            tempMuxed.delete()
            stagingDir.deleteRecursively()
        }
    }

    private fun toMedia3Format(format: MediaFormat, rotation: Int): Format {
        val mime = format.getString(MediaFormat.KEY_MIME).orEmpty()
        val initData = mutableListOf<ByteArray>()
        var csdIndex = 0
        while (true) {
            val buf = format.getByteBuffer("csd-$csdIndex") ?: break
            val dup = buf.duplicate()
            val bytes = ByteArray(dup.remaining())
            dup.get(bytes)
            if (bytes.isNotEmpty()) initData += bytes
            csdIndex++
        }
        val builder = Format.Builder()
            .setSampleMimeType(mime)
            .setInitializationData(initData)
        if (mime.startsWith("video/")) {
            val w = format.getIntegerOrDefault(MediaFormat.KEY_WIDTH, 0)
            val h = format.getIntegerOrDefault(MediaFormat.KEY_HEIGHT, 0)
            if (w > 0) builder.setWidth(w)
            if (h > 0) builder.setHeight(h)
            if (rotation != 0) builder.setRotationDegrees(rotation)
            val fps = format.getFrameRateOrZero()
            if (fps > 0f) builder.setFrameRate(fps)
        } else if (mime.startsWith("audio/")) {
            val sr = format.getIntegerOrDefault(MediaFormat.KEY_SAMPLE_RATE, 0)
            val ch = format.getIntegerOrDefault(MediaFormat.KEY_CHANNEL_COUNT, 0)
            if (sr > 0) builder.setSampleRate(sr)
            if (ch > 0) builder.setChannelCount(ch)
        }
        return builder.build()
    }

    private fun MediaFormat.getIntegerOrDefault(key: String, default: Int): Int =
        if (containsKey(key)) runCatching { getInteger(key) }.getOrDefault(default) else default

    private fun MediaFormat.getFrameRateOrZero(): Float {
        if (!containsKey(MediaFormat.KEY_FRAME_RATE)) return 0f
        return runCatching { getInteger(MediaFormat.KEY_FRAME_RATE).toFloat() }
            .recoverCatching { getFloat(MediaFormat.KEY_FRAME_RATE) }
            .getOrDefault(0f)
    }
}
