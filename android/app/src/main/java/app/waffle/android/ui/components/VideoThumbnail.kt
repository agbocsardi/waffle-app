package app.waffle.android.ui.components

import android.content.Context
import android.media.MediaMetadataRetriever
import android.util.LruCache
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.media.clipUri
import app.waffle.android.ui.media.demoAssetName
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

// VideoThumbnail is one still from a clip: a bundled demo clip ("demo:anna.mp4"
// in the cache) or something recorded on this device (a file path). The frame is
// grabbed and decoded off the main thread, kept in memory, cropped to fill its
// box, and cut to a rounded rectangle; the clip's own aspect ratio is never
// changed (design/ui-build.md).
@Composable
fun VideoThumbnail(
    localPath: String,
    modifier: Modifier = Modifier,
    corner: Dp = 18.dp,
) {
    val context = LocalContext.current
    val frame = rememberVideoFrame(context, localPath)
    Box(
        modifier = modifier
            .clip(RoundedCornerShape(corner))
            .background(MaterialTheme.colorScheme.surfaceVariant),
    ) {
        if (frame != null) {
            Image(
                bitmap = frame,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier.fillMaxSize(),
            )
        }
    }
}

@Composable
private fun rememberVideoFrame(context: Context, localPath: String): ImageBitmap? {
    val state = produceState(initialValue = VideoFrames.peek(localPath), key1 = localPath) {
        if (value == null) {
            val appContext = context.applicationContext
            value = withContext(Dispatchers.IO) { VideoFrames.get(appContext, localPath) }
        }
    }
    return state.value
}

private object VideoFrames {
    // Half a second in: past any fade, and before a clip too short to have one.
    private const val FRAME_AT_MICROS = 500_000L

    // A handful of portrait stills is a few megabytes; the demo has four clips.
    private val cache = LruCache<String, ImageBitmap>(16)

    fun peek(localPath: String): ImageBitmap? = cache.get(localPath)

    fun get(context: Context, localPath: String): ImageBitmap? {
        peek(localPath)?.let { return it }
        val retriever = MediaMetadataRetriever()
        val bitmap = try {
            setSource(context, retriever, localPath)
            retriever.getFrameAtTime(FRAME_AT_MICROS, MediaMetadataRetriever.OPTION_CLOSEST_SYNC)
        } catch (e: Exception) {
            // A missing or unreadable clip has no still; the tile keeps its
            // surface colour rather than failing the screen.
            null
        } finally {
            retriever.release()
        }
        return bitmap?.asImageBitmap()?.also { cache.put(localPath, it) }
    }

    private fun setSource(context: Context, retriever: MediaMetadataRetriever, localPath: String) {
        val asset = demoAssetName(localPath)
        if (asset == null) {
            retriever.setDataSource(context, clipUri(localPath))
            return
        }
        // Bundled demo clips: AGP stores media assets uncompressed, so the app
        // can hand the retriever the descriptor instead of a copy of the file.
        context.assets.openFd(asset).use { descriptor ->
            retriever.setDataSource(
                descriptor.fileDescriptor,
                descriptor.startOffset,
                descriptor.length,
            )
        }
    }
}
