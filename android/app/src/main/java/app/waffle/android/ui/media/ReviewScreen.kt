package app.waffle.android.ui.media

import android.net.Uri
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.Player
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.compose.PlayerSurface
import java.io.File

// Review is the last look before a waffle leaves: it loops what the camera just
// recorded, and the only two things on screen are Retake and Send
// (design/ui-build.md).
@Composable
fun ReviewScreen(
    file: File,
    sending: Boolean,
    problem: String?,
    onRetake: () -> Unit,
    /// The length and shape of the file, which the core keeps on the waffle.
    onSend: (durationMs: Long, aspectWidth: Long, aspectHeight: Long) -> Unit,
) {
    val context = LocalContext.current
    val lifecycleOwner = context.lifecycleOwnerOrNull()
    val player = remember(file) {
        ExoPlayer.Builder(context).build().apply {
            setAudioAttributes(
                AudioAttributes.Builder()
                    .setContentType(C.AUDIO_CONTENT_TYPE_MOVIE)
                    .setUsage(C.USAGE_MEDIA)
                    .build(),
                true,
            )
            // A review that stops on the last frame makes you press play to see
            // the end again; looping shows it without asking.
            repeatMode = Player.REPEAT_MODE_ONE
            setMediaItem(MediaItem.fromUri(Uri.fromFile(file)))
            prepare()
            playWhenReady = true
        }
    }

    LightSystemBarIcons()

    DisposableEffect(player) {
        onDispose { player.release() }
    }
    DisposableEffect(lifecycleOwner, player) {
        val owner = lifecycleOwner
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) player.pause()
        }
        owner?.lifecycle?.addObserver(observer)
        onDispose { owner?.lifecycle?.removeObserver(observer) }
    }

    Box(
        Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        // FIT, not zoom: this is my own recording, and a review that crops the
        // edges hides what I am about to send.
        PlayerSurface(player, Modifier.fillMaxSize())
        // A floor for the buttons: white on white was unreadable on a bright clip.
        Box(
            Modifier
                .align(Alignment.BottomCenter)
                .fillMaxSize()
                .background(
                    Brush.verticalGradient(
                        0.6f to Color.Transparent,
                        1f to Color.Black.copy(alpha = 0.55f),
                    ),
                ),
        )
        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .navigationBarsPadding()
                .padding(horizontal = 20.dp, vertical = 18.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            // A failed save keeps the clip and says so here, rather than
            // interrupting with a dialog.
            problem?.let {
                Text(
                    it,
                    color = Color.White,
                    style = MaterialTheme.typography.bodySmall,
                )
            }
            Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                OutlinedButton(
                    onClick = onRetake,
                    enabled = !sending,
                    modifier = Modifier.weight(1f),
                    colors = ButtonDefaults.outlinedButtonColors(contentColor = Color.White),
                    border = BorderStroke(1.dp, Color.White.copy(alpha = 0.6f)),
                ) {
                    Text("Retake")
                }
                Button(
                    colors = ButtonDefaults.buttonColors(
                        containerColor = Color.White,
                        contentColor = Color.Black,
                    ),
                    enabled = !sending,
                    onClick = {
                        // The real length and shape, so the thumbnail's badge, the
                        // player's bar and the waffle's aspect agree with the file.
                        val length = player.duration.takeIf { it > 0L } ?: 0L
                        val size = player.videoSize
                        onSend(length, size.width.toLong(), size.height.toLong())
                    },
                    modifier = Modifier.weight(1f),
                ) {
                    Text(if (sending) "Sending" else "Send", style = MaterialTheme.typography.labelLarge)
                }
            }
        }
    }
}
