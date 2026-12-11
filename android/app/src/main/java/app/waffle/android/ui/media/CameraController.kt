package app.waffle.android.ui.media

import android.content.Context
import android.media.MediaFormat
import android.util.Range
import androidx.camera.core.CameraSelector
import androidx.camera.core.Preview
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.camera.lifecycle.awaitInstance
import androidx.camera.video.FallbackStrategy
import androidx.camera.video.FileOutputOptions
import androidx.camera.video.Quality
import androidx.camera.video.QualitySelector
import androidx.camera.video.Recorder
import androidx.camera.video.Recording
import androidx.camera.video.VideoCapture
import androidx.camera.video.VideoRecordEvent
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.lifecycle.LifecycleOwner
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

/// Two minutes is the target, not a limit: the timer changes colour there and
/// recording carries on (design/sketches/main-loop.html).
const val TARGET_RECORDING_MS = 120_000L

/// The only hard stop: the record's 1000 segments of about 6 s, roughly 100
/// minutes, which no normal waffle reaches (spec/media.md).
const val MAX_RECORDING_MS = 6_000_000L

/// Published video is capped at 2.5 Mbps, and the sound is a 64 kbps mono AAC
/// track: the picture is the point (spec/media.md).
private const val VIDEO_BITRATE = 2_500_000
private const val AUDIO_BITRATE = 64_000

// Whether this device can record HEVC. Asking walks the whole codec list, slow
// the first time, so it is asked once per process and never on the main thread.
private val hevcRecordable: Boolean by lazy {
    MediaFormat.MIMETYPE_VIDEO_HEVC in Recorder.getSupportedVideoMimeTypes()
}

/// Answers the codec question ahead of the first Record, off the main thread.
suspend fun warmRecorder() {
    withContext(Dispatchers.Default) { hevcRecordable }
}

/// CameraController is the whole CaptureX side of recording: one preview, one
/// VideoCapture<Recorder> at 720p, front camera first, bound to the screen's
/// lifecycle so the lens closes when the screen does. The composables only press
/// its buttons.
class CameraController(
    private val context: Context,
    private val lifecycleOwner: LifecycleOwner,
    private val onRecorded: (File) -> Unit,
) {
    /// Front camera first: a waffle is a message to someone, so they should see
    /// a face (design/ui-build.md). A device with only one lens starts on that
    /// one; flipping is only offered when there is another to turn to.
    var lensFacing by mutableStateOf(CameraSelector.LENS_FACING_FRONT)
        private set
    var canFlip by mutableStateOf(false)
        private set
    var ready by mutableStateOf(false)
        private set
    var noCamera by mutableStateOf(false)
        private set
    var recording by mutableStateOf(false)
        private set
    var problem by mutableStateOf<String?>(null)
        private set

    private var provider: ProcessCameraProvider? = null
    private var videoCapture: VideoCapture<Recorder>? = null
    private var active: Recording? = null
    private var disposed = false
    /// Set when an HEVC take failed in the encoder; the camera is rebound with
    /// the default codec (RecordScreen keys its bind on this).
    var hevcRefused by mutableStateOf(false)
        private set
    private var boundHevc = false

    /// The CameraX recorder, asked for HEVC when hevc is set (bind checks the
    /// device can): the pinned version exposes the codec and a bitrate cap on
    /// `Recorder.Builder`, so a waffle is recorded straight into the format the
    /// spec publishes and never needs a transcoding pass (spec/media.md,
    /// "Recording").
    private fun recorder(hevc: Boolean): Recorder = Recorder.Builder()
        // 720p at most (published video stays <= 720p); a device without it
        // falls back to a lower quality, never a higher one.
        .setQualitySelector(
            QualitySelector.from(Quality.HD, FallbackStrategy.lowerQualityThan(Quality.HD)),
        )
        .apply {
            if (hevc) {
                setVideoMimeType(MediaFormat.MIMETYPE_VIDEO_HEVC)
            }
            setTargetVideoEncodingBitRate(VIDEO_BITRATE)
            setAudioMimeType(MediaFormat.MIMETYPE_AUDIO_AAC)
            setTargetAudioEncodingBitRate(AUDIO_BITRATE)
            setTargetAudioChannelCount(1)
        }
        .build()

    /// Binds preview and recorder, again after a flip. A device without the
    /// requested lens, or one that refuses the bind, leaves noCamera set and the
    /// screen explains it.
    suspend fun bind(surfaceProvider: Preview.SurfaceProvider) {
        problem = null
        val prov = runCatching { ProcessCameraProvider.awaitInstance(context) }.getOrNull()
        if (prov == null) {
            noCamera = true
            ready = false
            return
        }
        provider = prov
        val front = runCatching { prov.hasCamera(CameraSelector.DEFAULT_FRONT_CAMERA) }
            .getOrDefault(false)
        val back = runCatching { prov.hasCamera(CameraSelector.DEFAULT_BACK_CAMERA) }
            .getOrDefault(false)
        canFlip = front && back
        if (!front && !back) {
            noCamera = true
            ready = false
            return
        }
        // Stay on the front unless this device does not have it (or has no back
        // camera to flip back to).
        lensFacing = when {
            lensFacing == CameraSelector.LENS_FACING_FRONT && !front -> CameraSelector.LENS_FACING_BACK
            lensFacing == CameraSelector.LENS_FACING_BACK && !back -> CameraSelector.LENS_FACING_FRONT
            else -> lensFacing
        }
        val selector = CameraSelector.Builder().requireLensFacing(lensFacing).build()
        // A device (or an emulator) whose encoder refuses HEVC still records,
        // just in the library's default codec.
        val hevc = !hevcRefused && withContext(Dispatchers.Default) { hevcRecordable }
        val recorder = runCatching { recorder(hevc = hevc) }
            .onSuccess { boundHevc = hevc }
            .recoverCatching { recorder(hevc = false).also { boundHevc = false } }
            .getOrNull()
        if (recorder == null) {
            problem = "This camera cannot record video."
            noCamera = true
            ready = false
            return
        }
        // 24 fps is the cap, not 30: at the spec's 2.5 Mbps every extra frame
        // costs picture quality, and a software encoder that cannot keep up with
        // 30 produces takes the muxer refuses (verified on the API 36 emulator).
        val video = VideoCapture.Builder(recorder)
            .setTargetFrameRate(Range(15, 24))
            .build()
        val preview = Preview.Builder()
            .setTargetFrameRate(Range(15, 24))
            .build()
        preview.setSurfaceProvider(surfaceProvider)
        val bound = runCatching {
            prov.unbindAll()
            prov.bindToLifecycle(lifecycleOwner, selector, preview, video)
        }.isSuccess
        if (!bound) {
            noCamera = true
            ready = false
            return
        }
        videoCapture = video
        noCamera = false
        ready = true
    }

    fun flip() {
        if (recording || !canFlip) return
        lensFacing = if (lensFacing == CameraSelector.LENS_FACING_FRONT) {
            CameraSelector.LENS_FACING_BACK
        } else {
            CameraSelector.LENS_FACING_FRONT
        }
    }

    fun start(withAudio: Boolean) {
        val video = videoCapture ?: return
        if (recording) return
        val file = newRecordingFile(context)
        val options = FileOutputOptions.Builder(file)
            .setDurationLimitMillis(MAX_RECORDING_MS)
            .build()
        problem = null
        recording = true
        val started = runCatching {
            var pending = video.output.prepareRecording(context, options)
            if (withAudio) pending = pending.withAudioEnabled()
            pending.start(ContextCompat.getMainExecutor(context)) { event ->
                if (event is VideoRecordEvent.Finalize) finish(file, event)
            }
        }.getOrNull()
        if (started == null) {
            recording = false
            file.delete()
            problem = "The camera did not start recording."
            return
        }
        active = started
    }

    fun stop() {
        active?.stop()
    }

    fun unbind() {
        disposed = true
        val stopping = active
        active = null
        // An interrupted recording finalises into the discard path above; stop()
        // is a no-op on one that already ended.
        stopping?.stop()
        recording = false
        provider?.unbindAll()
        provider = null
        videoCapture = null
        ready = false
    }

    private fun finish(file: File, event: VideoRecordEvent.Finalize) {
        recording = false
        active = null
        // The screen is gone by the time an interrupted recording finalises.
        if (disposed) {
            file.delete()
            return
        }
        // Hitting the two-minute limit is a normal end, not a failure.
        val usable = !event.hasError() ||
            event.error == VideoRecordEvent.Finalize.ERROR_DURATION_LIMIT_REACHED
        if (!usable || !file.exists() || file.length() == 0L) {
            file.delete()
            // An encoder can list HEVC and still fail on the real stream; the
            // next take then uses the default codec instead of failing again.
            val encoderFailed = event.error == VideoRecordEvent.Finalize.ERROR_ENCODING_FAILED ||
                event.error == VideoRecordEvent.Finalize.ERROR_NO_VALID_DATA
            if (boundHevc && encoderFailed) {
                hevcRefused = true
                problem = "That recording did not save. Try again."
                return
            }
            problem = "That recording did not save."
            return
        }
        onRecorded(file)
    }
}
