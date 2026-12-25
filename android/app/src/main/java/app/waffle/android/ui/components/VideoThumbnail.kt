package app.waffle.android.ui.components

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.media.MediaMetadataRetriever
import android.util.LruCache
import androidx.compose.animation.core.Animatable
import androidx.compose.animation.core.tween
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.key
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.media.clipUri
import app.waffle.android.ui.media.demoAssetName
import java.io.File
import java.util.UUID
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

// VideoThumbnail is one still from a clip: a bundled demo clip ("demo:anna.mp4"
// in the cache) or something recorded on this device (a file path). The frame is
// cropped to fill its box and cut to a rounded rectangle; the clip's own aspect
// ratio is never changed (design/ui-build.md).
//
// A still that has to be fetched fades in instead of popping; one already in
// memory is drawn on the first frame.
@Composable
fun VideoThumbnail(
    localPath: String,
    modifier: Modifier = Modifier,
    corner: Dp = 18.dp,
) {
    val frame = rememberVideoFrame(localPath)
    Box(
        modifier = modifier
            .clip(RoundedCornerShape(corner))
            .background(MaterialTheme.colorScheme.surfaceVariant),
    ) {
        if (frame != null) {
            val alpha = remember(localPath) { Animatable(if (frame.fromMemory) 1f else 0f) }
            if (!frame.fromMemory) {
                LaunchedEffect(alpha) { alpha.animateTo(1f, tween(FADE_IN_MS)) }
            }
            Image(
                bitmap = frame.image,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier
                    .fillMaxSize()
                    .graphicsLayer { this.alpha = alpha.value },
            )
        }
    }
}

/// A clip's still drawn the way the player draws the clip itself: cropped to
/// fill when it is portrait, fitted when it is landscape. The player shows it
/// until the first frame is on screen.
@Composable
fun VideoPoster(localPath: String, modifier: Modifier = Modifier) {
    val image = rememberVideoFrame(localPath)?.image ?: return
    Image(
        bitmap = image,
        contentDescription = null,
        contentScale = if (image.height >= image.width) ContentScale.Crop else ContentScale.Fit,
        modifier = modifier,
    )
}

/// Starts fetching stills a screen is about to show, so they are in memory by
/// the time it draws (the Friends tab, say, while Today is up).
suspend fun prefetchVideoFrames(context: Context, localPaths: Collection<String>) {
    val app = context.applicationContext
    localPaths.forEach { VideoFrames.prefetch(app, it) }
}

private const val FADE_IN_MS = 150

private class Frame(val image: ImageBitmap, val fromMemory: Boolean)

// produceState retains its value across producer key changes. Reset the
// state itself when a reused row or player starts showing a different clip.
@Composable
private fun rememberVideoFrame(localPath: String): Frame? = key(localPath) {
    if (localPath.isBlank()) return null
    val context = LocalContext.current.applicationContext
    val state = produceState(
        initialValue = VideoFrames.peek(localPath)?.let { Frame(it, fromMemory = true) },
        key1 = localPath,
    ) {
        if (value == null) {
            value = VideoFrames.get(context, localPath)?.let { Frame(it, fromMemory = false) }
        }
    }
    state.value
}

/// VideoFrames finds a clip's still the cheapest way it can: memory, then a
/// small JPEG in the app's cache folder, and only then by decoding the video.
/// Decoding a video frame takes a hardware decoder and tens of milliseconds;
/// the JPEG takes a few, so a cold start shows its thumbnails almost at once.
private object VideoFrames {
    // Half a second in: past any fade, and before a clip too short to have one.
    private const val FRAME_AT_MICROS = 500_000L
    private const val JPEG_QUALITY = 85

    // Sized in bytes, an eighth of the heap at most: stills are a few hundred
    // kilobytes each once scaled, so this holds every one a screen shows.
    private val cache = object : LruCache<String, ImageBitmap>(
        (Runtime.getRuntime().maxMemory() / 8).coerceAtMost(48L shl 20).toInt(),
    ) {
        override fun sizeOf(key: String, value: ImageBitmap): Int = value.width * value.height * 4
    }

    // Hardware video decoders are few, and a burst of retrievers can fail to
    // get one; two at a time keeps them all succeeding and still overlaps I/O.
    // Fetches run in their own scope, so a tile scrolled away mid-fetch does not
    // waste the work another tile (or the next visit) is about to want.
    @OptIn(ExperimentalCoroutinesApi::class)
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO.limitedParallelism(2))

    // One fetch per clip however many tiles ask at once (Today's carousel and
    // the Friends row show the same clip).
    private val inFlight = HashMap<String, Deferred<ImageBitmap?>>()

    fun peek(localPath: String): ImageBitmap? = cache.get(localPath)

    // Submit one speculative request at a time across all rows. Visible
    // tiles bypass this lock and share any decode already in progress.
    private val prefetchLock = Mutex()

    suspend fun prefetch(context: Context, localPath: String) {
        if (localPath.isBlank() || peek(localPath) != null) return
        prefetchLock.withLock { get(context, localPath) }
    }

    suspend fun get(context: Context, localPath: String): ImageBitmap? =
        peek(localPath) ?: fetch(context, localPath).await()

    private fun fetch(context: Context, localPath: String): Deferred<ImageBitmap?> =
        synchronized(inFlight) {
            inFlight.getOrPut(localPath) {
                scope.async {
                    try {
                        runCatching { load(context, localPath) }.getOrNull()
                            ?.also { cache.put(localPath, it) }
                    } finally {
                        synchronized(inFlight) { inFlight.remove(localPath) }
                    }
                }
            }
        }

    private fun load(context: Context, localPath: String): ImageBitmap? {
        val file = diskFile(context, localPath)
        file?.takeIf { it.isFile }?.let { stored ->
            BitmapFactory.decodeFile(stored.path)?.let { return it.asImageBitmap() }
        }
        val bitmap = grab(context, localPath) ?: return null
        file?.let { store(bitmap, it) }
        return bitmap.asImageBitmap()
    }

    // grab decodes the still at a size the largest tile can use, about half the
    // screen across, rather than the full 720p frame.
    private fun grab(context: Context, localPath: String): Bitmap? {
        val retriever = MediaMetadataRetriever()
        return try {
            setSource(context, retriever, localPath)
            val across = context.resources.displayMetrics.widthPixels / 2
            retriever.getScaledFrameAtTime(
                FRAME_AT_MICROS,
                MediaMetadataRetriever.OPTION_CLOSEST_SYNC,
                across,
                across * 2,
            )
        } catch (e: Exception) {
            // A missing or unreadable clip has no still; the tile keeps its
            // surface colour rather than failing the screen.
            null
        } finally {
            retriever.release()
        }
    }

    // The JPEG for a clip, named for the clip's identity: a recording's path,
    // size and change time, or a demo clip's name and the install it came in,
    // so a changed clip never shows a stale still.
    private fun diskFile(context: Context, localPath: String): File? {
        val version = demoAssetName(localPath)?.let {
            context.packageManager.getPackageInfo(context.packageName, 0).lastUpdateTime
        } ?: File(localPath).takeIf { it.isFile }?.let { "${it.length()}-${it.lastModified()}" }
            ?: return null
        val name = UUID.nameUUIDFromBytes("$localPath|$version".toByteArray()).toString()
        return File(File(context.cacheDir, "thumbnails"), "$name.jpg")
    }

    private fun store(bitmap: Bitmap, file: File) {
        runCatching {
            file.parentFile?.mkdirs()
            val tmp = File(file.parentFile, "${file.name}.tmp")
            tmp.outputStream().use { bitmap.compress(Bitmap.CompressFormat.JPEG, JPEG_QUALITY, it) }
            if (!tmp.renameTo(file)) tmp.delete()
        }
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
