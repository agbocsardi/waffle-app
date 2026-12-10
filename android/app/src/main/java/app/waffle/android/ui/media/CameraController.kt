package app.waffle.android.ui.media

import android.content.Context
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

/// A waffle is two minutes at most; the recorder stops at the limit and the
/// timer counts to the same number.
const val MAX_RECORDING_MS = 120_000L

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
        val recorder = Recorder.Builder()
            // 720p, and a device that cannot do it may fall back to a lower or,
            // failing that, a higher quality, but never to a stretched picture.
            .setQualitySelector(
                QualitySelector.from(Quality.HD, FallbackStrategy.lowerQualityOrHigherThan(Quality.SD)),
            )
            .build()
        val video = VideoCapture.Builder(recorder)
            .setTargetFrameRate(Range(24, 30))
            .build()
        val preview = Preview.Builder()
            .setTargetFrameRate(Range(24, 30))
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
            problem = "That recording did not save."
            return
        }
        onRecorded(file)
    }
}
