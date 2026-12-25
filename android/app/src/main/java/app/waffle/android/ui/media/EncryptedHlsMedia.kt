package app.waffle.android.ui.media

import android.net.Uri
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.MimeTypes
import androidx.media3.datasource.BaseDataSource
import androidx.media3.datasource.DataSource
import androidx.media3.datasource.DataSpec
import androidx.media3.exoplayer.hls.DefaultHlsDataSourceFactory
import androidx.media3.exoplayer.hls.HlsMediaSource
import app.waffle.core.mobile.MediaSource
import java.io.IOException
import java.util.Locale

// Shared HLS playback bridge over the core's verified MediaSource
// (OpenRemoteMedia for live encrypted waffles, OpenEncryptedMedia for the demo
// spike). Decrypted init and segment bytes live only in memory for the single
// Media3 read and never touch disk (spec/media.md § Playback).

internal const val WAFFLE_MEDIA_SCHEME = "waffle-media"
private const val INIT_NAME = "init.mp4"
private val SEGMENT_NAME = Regex("""^seg(\d+)\.m4s$""")

private sealed interface MediaPart {
    data object Playlist : MediaPart
    data object Init : MediaPart
    data class Segment(val index: Int) : MediaPart
}

internal fun buildHlsPlaylist(segmentDurationsMs: List<Long>): String {
    val longestMs = segmentDurationsMs.maxOrNull() ?: 0L
    val targetDurationSec = ((longestMs + 999L) / 1000L).coerceAtLeast(1L)
    return buildString {
        appendLine("#EXTM3U")
        appendLine("#EXT-X-VERSION:7")
        appendLine("#EXT-X-TARGETDURATION:$targetDurationSec")
        appendLine("#EXT-X-MEDIA-SEQUENCE:0")
        appendLine("#EXT-X-PLAYLIST-TYPE:VOD")
        appendLine("#EXT-X-MAP:URI=\"$INIT_NAME\"")
        segmentDurationsMs.forEachIndexed { i, durationMs ->
            val seconds = durationMs / 1000.0
            appendLine("#EXTINF:${String.format(Locale.ROOT, "%.3f", seconds)},")
            appendLine("seg$i.m4s")
        }
        appendLine("#EXT-X-ENDLIST")
    }
}

internal fun buildHlsPlaylist(source: MediaSource): String {
    val count = source.segmentCount().toInt()
    val durations = List(count) { i -> source.segmentDurationMs(i.toLong()) }
    return buildHlsPlaylist(durations)
}

internal fun encryptedHlsMediaSource(
    source: MediaSource,
    playlist: String = buildHlsPlaylist(source),
    uriHost: String = "waffle",
): HlsMediaSource {
    val safeHost = uriHost.filter { it.isLetterOrDigit() || it == '-' }.ifBlank { "waffle" }
    val playlistUri = Uri.parse("$WAFFLE_MEDIA_SCHEME://$safeHost/playlist.m3u8")
    return HlsMediaSource.Factory(
        DefaultHlsDataSourceFactory(CoreMediaDataSourceFactory(source, playlist.toByteArray())),
    ).createMediaSource(
        MediaItem.Builder()
            .setUri(playlistUri)
            .setMimeType(MimeTypes.APPLICATION_M3U8)
            .build(),
    )
}

private fun partOf(uri: Uri): MediaPart {
    val name = uri.path.orEmpty().trimStart('/')
    return when {
        name == "playlist.m3u8" -> MediaPart.Playlist
        name == INIT_NAME -> MediaPart.Init
        else -> SEGMENT_NAME.find(name)?.groupValues?.get(1)?.toIntOrNull()
            ?.let(MediaPart::Segment)
            ?: throw IOException("waffle-media: not a part of the playlist: $uri")
    }
}

private class CoreMediaDataSource(
    private val source: MediaSource,
    private val playlist: ByteArray,
) : BaseDataSource(/* isNetwork= */ false) {

    private var uri: Uri? = null
    private var bytes: ByteArray = EMPTY_BYTES
    private var windowStart = 0
    private var windowLength = 0L

    override fun open(dataSpec: DataSpec): Long {
        transferInitializing(dataSpec)
        uri = dataSpec.uri
        val part = partOf(dataSpec.uri)
        bytes = try {
            when (part) {
                MediaPart.Playlist -> playlist
                MediaPart.Init -> source.codecInit()
                is MediaPart.Segment -> source.segment(part.index.toLong())
            }
        } catch (e: Exception) {
            throw IOException("waffle-media: ${dataSpec.uri}: ${e.message}", e)
        }
        if (dataSpec.position > bytes.size) {
            throw IOException(
                "waffle-media: ${dataSpec.uri}: position ${dataSpec.position} is past ${bytes.size} bytes",
            )
        }
        windowStart = dataSpec.position.toInt()
        val available = (bytes.size - windowStart).toLong()
        windowLength = if (dataSpec.length == C.LENGTH_UNSET.toLong()) {
            available
        } else {
            minOf(dataSpec.length, available)
        }
        transferStarted(dataSpec)
        return windowLength
    }

    override fun read(buffer: ByteArray, offset: Int, length: Int): Int {
        if (windowLength == 0L) return C.RESULT_END_OF_INPUT
        val toRead = minOf(length.toLong(), windowLength).toInt()
        System.arraycopy(bytes, windowStart, buffer, offset, toRead)
        windowStart += toRead
        windowLength -= toRead
        bytesTransferred(toRead)
        return toRead
    }

    override fun getUri(): Uri? = uri

    override fun close() {
        uri = null
        bytes = EMPTY_BYTES
        windowStart = 0
        windowLength = 0L
        transferEnded()
    }

    private companion object {
        val EMPTY_BYTES = ByteArray(0)
    }
}

private class CoreMediaDataSourceFactory(
    private val source: MediaSource,
    private val playlist: ByteArray,
) : DataSource.Factory {
    override fun createDataSource(): DataSource = CoreMediaDataSource(source, playlist)
}
