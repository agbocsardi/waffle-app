package app.waffle.android.ui.media.spike

import android.content.Context
import android.os.SystemClock
import android.util.Log
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Slider
import androidx.compose.material3.SliderState
import androidx.compose.material3.SliderDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.compose.PlayerSurface
import app.waffle.android.data.formatDuration
import app.waffle.android.ui.media.CloseDisc
import app.waffle.android.ui.media.LightSystemBarIcons
import app.waffle.android.ui.media.lifecycleOwnerOrNull
import kotlin.math.abs
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext

// The encrypted-playback spike's screen (spec/media.md, the spike's item 2): the
// committed encrypted demo, played through Media3 over a data source the app
// answers from the core. It exists to be measured on a device, so it prints the
// numbers that matter — time to the first frame on open, and time from each
// seekTo to the first frame at the new position — on screen and in logcat.
// Reached only from Settings' Developer section in a debug build.

/// What the screen measured for one measurement: the first rendered frame, or,
/// if the frame callback has not come yet, playback becoming ready and playing
/// (Player.Listener's two signals for "the new picture is up").
internal enum class FirstFrameSignal(val label: String) {
    Frame("first frame"),
    Playing("ready + playing"),
}

internal data class SeekSample(
    val targetMs: Long,
    val latencyMs: Long,
    val signal: FirstFrameSignal,
)

/// The four seeks the spike asks for: forward twice, past the end of the last
/// full segment, and back.
internal val SPIKE_SEEKS_MS = listOf(3_000L, 14_000L, 29_000L, 8_000L)

/// Positions closer than this to the seek's target count as the new position.
/// Segments are 6 s, so a frame from the old one is far outside it.
private const val SEEK_TOLERANCE_MS = 1_500L

private const val TAG = "WaffleEncryptedMedia"

/// One measurement in flight: when it started and what has been seen of it.
/// Both signals are kept, and the frame one wins once it arrives, so the screen
/// prefers "first rendered frame" and says so when it falls back.
private class Measure(private val startedAt: Long) {
    private var playingMs: Long? = null
    private var frameMs: Long? = null

    /// mark records the first sighting of one signal; it returns true when this
    /// changed the answer, so a repeated callback is not measured twice.
    fun mark(signal: FirstFrameSignal, now: Long): Boolean = when (signal) {
        FirstFrameSignal.Frame ->
            if (frameMs != null) false else { frameMs = now - startedAt; true }
        FirstFrameSignal.Playing ->
            if (playingMs != null) false else { playingMs = now - startedAt; true }
    }

    val latencyMs: Long? get() = frameMs ?: playingMs

    val signal: FirstFrameSignal?
        get() = when {
            frameMs != null -> FirstFrameSignal.Frame
            playingMs != null -> FirstFrameSignal.Playing
            else -> null
        }
}

/// A seek waiting for its first frame.
private class PendingSeek(val targetMs: Long) {
    val measure = Measure(SystemClock.elapsedRealtime())

    /// Its place in the screen's list, once it has a number to show.
    var sampleIndex = -1
}

/// SpikePlayerState owns the ExoPlayer and the measurements. It is remembered by
/// the screen and released with it, so leaving never leaves a decoder running.
internal class SpikePlayerState(context: Context, media: EncryptedDemoMedia, openedAt: Long) {
    val player: ExoPlayer = ExoPlayer.Builder(context).build()

    var positionMs by mutableStateOf(0L)
        private set
    var durationMs by mutableStateOf(0L)
        private set

    /// Time from starting fixture loading to the first frame or playing signal,
    /// including the fixture copy, core open and player preparation.
    var openLatencyMs by mutableStateOf<Long?>(null)
        private set
    var openSignal by mutableStateOf<FirstFrameSignal?>(null)
        private set

    /// One entry per seek, in the order they were asked for.
    val samples = mutableStateListOf<SeekSample>()

    /// Why playback stopped, as the player reports it: a missing decoder is the
    /// interesting case on an emulator.
    var failure by mutableStateOf<String?>(null)
        private set

    // Started before fixture loading, so this covers the whole opening path.
    private val open = Measure(openedAt)
    private var pending: PendingSeek? = null
    private var released = false

    private val listener = object : Player.Listener {
        override fun onRenderedFirstFrame() = mark(FirstFrameSignal.Frame)

        override fun onIsPlayingChanged(isPlaying: Boolean) {
            if (isPlaying) mark(FirstFrameSignal.Playing)
        }

        override fun onPlayerError(error: PlaybackException) {
            failure = "${error.errorCodeName}: ${error.cause?.message ?: error.message}"
            Log.e(TAG, "playback failed", error)
        }
    }

    init {
        // A waffle has sound, so it takes audio focus like the player does.
        player.setAudioAttributes(
            AudioAttributes.Builder()
                .setContentType(C.AUDIO_CONTENT_TYPE_MOVIE)
                .setUsage(C.USAGE_MEDIA)
                .build(),
            true,
        )
        player.setMediaSource(media.hlsMediaSource())
        player.addListener(listener)
        player.prepare()
        player.playWhenReady = true
    }

    /// seekTo asks for a position and starts its measurement. The slider and the
    /// four buttons both come through here, so every seek is measured.
    fun seekTo(positionMs: Long) {
        if (released) return
        val target = positionMs.coerceIn(0L, durationMs.coerceAtLeast(0L))
        pending = PendingSeek(target)
        player.seekTo(target)
        player.play()
        Log.i(TAG, "seekTo ${formatDuration(target)} (${target} ms)")
    }

    /// tick copies the player's own fields into Compose state for the slider.
    fun tick() {
        if (released) return
        positionMs = player.currentPosition.coerceAtLeast(0L)
        durationMs = player.duration.takeIf { it > 0L } ?: 0L
    }

    fun release() {
        released = true
        player.release()
    }

    // mark lands one signal on the open measurement and on the seek in flight.
    private fun mark(signal: FirstFrameSignal) {
        if (released) return
        val now = SystemClock.elapsedRealtime()
        if (open.mark(signal, now)) {
            openLatencyMs = open.latencyMs
            openSignal = open.signal
            Log.i(
                TAG,
                "open: ${signal.label} after ${open.latencyMs} ms " +
                    "(playlist, init and the first segment all came from the core)",
            )
        }
        val seek = pending ?: return
        // A frame still on screen from before the seek is not the new position.
        if (abs(player.currentPosition - seek.targetMs) > SEEK_TOLERANCE_MS) return
        if (!seek.measure.mark(signal, now)) return
        val sample = SeekSample(
            targetMs = seek.targetMs,
            latencyMs = seek.measure.latencyMs ?: return,
            signal = seek.measure.signal ?: return,
        )
        if (seek.sampleIndex < 0) {
            samples.add(sample)
            seek.sampleIndex = samples.lastIndex
        } else {
            // The rendered frame landed after "ready + playing": replace the
            // fallback with the frame's number rather than adding a second row.
            samples[seek.sampleIndex] = sample
        }
        Log.i(
            TAG,
            "seek ${formatDuration(seek.targetMs)}: ${sample.signal.label} " +
                "after ${sample.latencyMs} ms",
        )
        // The frame's number is final; without it, playback becoming ready is
        // the best answer there is, and a later frame may still replace it.
        if (sample.signal == FirstFrameSignal.Frame) pending = null
    }
}

/// EncryptedPlaybackScreen loads the demo through the core off the main thread,
/// then hands it to the player. It is a full-screen developer screen: the
/// picture, the numbers, a slider and the four seeks the spike measures.
@Composable
internal fun EncryptedPlaybackScreen(onClose: () -> Unit) {
    val context = LocalContext.current
    // The copy and every core call block, so they run off the main thread, as
    // every core read does (data/WaffleStore.kt).
    val openedAt = remember { SystemClock.elapsedRealtime() }
    var opened by remember { mutableStateOf<EncryptedDemoMedia?>(null) }
    var failure by remember { mutableStateOf<String?>(null) }
    LaunchedEffect(Unit) {
        try {
            opened = withContext(Dispatchers.IO) { EncryptedDemoMedia.open(context) }
        } catch (e: Exception) {
            failure = e.message ?: e.javaClass.simpleName
            Log.e(TAG, "could not open the demo", e)
        }
    }

    LightSystemBarIcons()

    val media = opened
    if (media == null) {
        Box(Modifier.fillMaxSize().background(Color.Black), contentAlignment = Alignment.Center) {
            Text(
                failure ?: "Opening the encrypted demo…",
                color = Color.White,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier.padding(24.dp),
            )
            if (failure != null) {
                CloseDisc(onClick = onClose, modifier = Modifier.align(Alignment.TopEnd).padding(12.dp))
            }
        }
        return
    }

    val state = remember(media) { SpikePlayerState(context, media, openedAt) }
    DisposableEffect(state) { onDispose { state.release() } }

    // Watching is foreground work, just as in PlayerScreen. Also pause if the
    // fixture finished opening after the activity had already stopped.
    val lifecycleOwner = context.lifecycleOwnerOrNull()
    DisposableEffect(lifecycleOwner, state) {
        val owner = lifecycleOwner
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) state.player.pause()
        }
        owner?.lifecycle?.addObserver(observer)
        if (owner != null && !owner.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED)) {
            state.player.pause()
        }
        onDispose { owner?.lifecycle?.removeObserver(observer) }
    }

    Stage(state, media, onClose)
}

@Composable
private fun Stage(state: SpikePlayerState, media: EncryptedDemoMedia, onClose: () -> Unit) {
    // The slider follows playback; it only takes over while a finger is on it.
    // Its range is the clip's length, so it is made once the duration is known.
    val durationMs = state.durationMs
    val slider = remember(durationMs) {
        SliderState(0f, 0, 0f..durationMs.coerceAtLeast(1L).toFloat())
    }
    var dragging by remember { mutableStateOf(false) }
    LaunchedEffect(state, slider) {
        while (true) {
            state.tick()
            if (!dragging) slider.value = state.positionMs.coerceAtLeast(0L).toFloat()
            delay(100L)
        }
    }

    Box(Modifier.fillMaxSize().background(Color.Black)) {
        PlayerSurface(state.player, Modifier.fillMaxSize())

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .statusBarsPadding()
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Column(Modifier.weight(1f)) {
                Text(
                    "Encrypted playback test",
                    color = Color.White,
                    style = MaterialTheme.typography.titleSmall,
                )
                Text(
                    "${media.playlist.lines().count { it.startsWith("seg") }} segments from the core · Media3 HLS",
                    color = Color.White.copy(alpha = 0.7f),
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            CloseDisc(onClick = onClose)
        }

        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .fillMaxWidth()
                .background(Color.Black.copy(alpha = 0.55f))
                .navigationBarsPadding()
                .padding(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Measurements(state)
            // Dragging only moves the thumb; the seek happens on release, so one
            // drag asks the core for one segment instead of one per pixel.
            Slider(
                state = slider,
                onValueChange = { dragging = true },
                onValueChangeFinished = {
                    state.seekTo(slider.value.toLong())
                    dragging = false
                },
                colors = SliderDefaults.colors(
                    thumbColor = Color.White,
                    activeTrackColor = Color.White,
                    inactiveTrackColor = Color.White.copy(alpha = 0.3f),
                ),
            )
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.spacedBy(8.dp, Alignment.CenterHorizontally),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(
                    "${formatDuration(state.positionMs)} / ${formatDuration(state.durationMs)}",
                    color = Color.White.copy(alpha = 0.7f),
                    style = MaterialTheme.typography.bodySmall,
                )
                SPIKE_SEEKS_MS.forEach { target ->
                    OutlinedButton(
                        onClick = { state.seekTo(target) },
                        shape = RoundedCornerShape(10.dp),
                        contentPadding = PaddingValues(horizontal = 12.dp, vertical = 8.dp),
                        border = BorderStroke(1.dp, Color.White.copy(alpha = 0.35f)),
                        colors = ButtonDefaults.outlinedButtonColors(contentColor = Color.White),
                    ) {
                        Text(formatDuration(target), style = MaterialTheme.typography.labelLarge)
                    }
                }
            }
            state.failure?.let {
                Text(it, color = Color(0xFFFF8A80), style = MaterialTheme.typography.bodySmall)
            }
        }
    }
}

/// The numbers: the open, then one line per seek with its latency and which
/// signal answered it, then the summary the spec note quotes.
@Composable
private fun Measurements(state: SpikePlayerState) {
    val samples = state.samples.toList()
    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Text(
            state.openLatencyMs?.let {
                "Open to ${state.openSignal?.label ?: "frame"}: $it ms"
            } ?: "Opening…",
            color = Color.White,
            style = MaterialTheme.typography.bodySmall,
        )
        samples.forEach { sample ->
            Text(
                "Seek ${formatDuration(sample.targetMs)} → ${sample.latencyMs} ms (${sample.signal.label})",
                color = Color.White.copy(alpha = 0.8f),
                style = MaterialTheme.typography.bodySmall,
            )
        }
        if (samples.size >= 2) {
            Text(summary(samples.map { it.latencyMs }), color = Color.White, style = MaterialTheme.typography.bodySmall)
        }
    }
}

/// summary is the min/median/max the spec note records for a run of seeks.
internal fun summary(latenciesMs: List<Long>): String {
    if (latenciesMs.isEmpty()) return ""
    val sorted = latenciesMs.sorted()
    val median = sorted[sorted.size / 2]
    return "Seeks: min ${sorted.first()} / median $median / max ${sorted.last()} ms (${sorted.size})"
}
