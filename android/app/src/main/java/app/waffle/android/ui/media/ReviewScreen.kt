package app.waffle.android.ui.media

import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.material3.MaterialTheme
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
import app.waffle.android.data.Conversation
import app.waffle.android.data.WaffleStore
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import java.io.File

// Review is the last look before a waffle leaves: it loops what the camera just
// recorded, says who it is for, and the only two things to do are Retake and
// Send (design/ui-build.md, screen 12).
@Composable
fun ReviewScreen(
    file: File,
    sending: Boolean,
    problem: String?,
    store: WaffleStore,
    conversation: Conversation,
    onRetake: () -> Unit,
    onDiscard: () -> Unit,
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
        // Shades at both ends: the recipient and the close X need a floor at the
        // top, and white buttons need one at the bottom over a bright clip.
        Box(
            Modifier
                .align(Alignment.TopCenter)
                .fillMaxWidth()
                .background(
                    Brush.verticalGradient(
                        0f to Color.Black.copy(alpha = 0.5f),
                        1f to Color.Transparent,
                    ),
                )
                .statusBarsPadding()
                .padding(top = 8.dp, bottom = 40.dp),
        )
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
        CloseDisc(
            onClick = onDiscard,
            modifier = Modifier
                .align(Alignment.TopStart)
                .statusBarsPadding()
                .padding(start = 12.dp, top = 8.dp),
        )
        ConversationChip(
            store = store,
            conversation = conversation,
            modifier = Modifier
                .align(Alignment.TopCenter)
                .statusBarsPadding()
                .padding(start = 56.dp, end = 56.dp, top = 12.dp),
        )
        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .fillMaxWidth()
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
                WaffleSecondaryButton(
                    onClick = onRetake,
                    enabled = !sending,
                    onDark = true,
                    modifier = Modifier.weight(1f),
                ) {
                    Text("Retake")
                }
                WafflePrimaryButton(
                    onDark = true,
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
