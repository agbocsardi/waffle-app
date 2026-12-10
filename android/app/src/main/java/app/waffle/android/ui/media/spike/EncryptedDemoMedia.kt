package app.waffle.android.ui.media.spike

import android.content.Context
import android.content.res.AssetManager
import android.net.Uri
import android.util.Log
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.MimeTypes
import androidx.media3.datasource.BaseDataSource
import androidx.media3.datasource.DataSource
import androidx.media3.datasource.DataSpec
import androidx.media3.exoplayer.hls.DefaultHlsDataSourceFactory
import androidx.media3.exoplayer.hls.HlsMediaSource
import app.waffle.core.mobile.MediaSource
import app.waffle.core.mobile.Mobile
import java.io.File
import java.io.IOException
import java.util.Locale

// The encrypted-playback spike (spec/media.md, "The spike must prove", item 2):
// the committed demo waffle is played as the real thing will be, an HLS
// playlist over the core's decrypted segments, so Media3 does all the segment
// selection and seeking and nothing here reimplements playback.
//
// The fixture is sealed AES-GCM. Its blobs are copied out of the APK once,
// still sealed, because the core reads one file per CID from a directory; only
// the core decrypts, and only in memory. The playlist and the data source in
// this file are the Android half of spec/media.md § Playback.

/// The scheme the app answers itself. A waffle's segments never exist as files
/// or URLs, so Media3 asks this data source instead of a network or the disk.
internal const val WAFFLE_MEDIA_SCHEME = "waffle-media"

private const val TAG = "WaffleEncryptedMedia"

/// One request inside the local playlist, as the data source sees it.
private sealed interface MediasPart {
    data object Playlist : MediasPart
    data object Init : MediasPart
    data class Segment(val index: Int) : MediasPart
}

/// EncryptedDemoMedia is the demo fixture ready to play: the core's opened
/// MediaSource, the playlist the app writes over it, and the data source that
/// answers that playlist from the core.
internal class EncryptedDemoMedia private constructor(
    private val source: MediaSource,
    val playlist: String,
) {
    /// The demo as Media3 plays it: a VOD HLS playlist whose every URI this app
    /// answers, so Media3 never learns that the bytes were encrypted.
    fun hlsMediaSource(): HlsMediaSource = HlsMediaSource.Factory(
        DefaultHlsDataSourceFactory(EncryptedMediaDataSourceFactory(source, playlist.toByteArray())),
    ).createMediaSource(
        MediaItem.Builder()
            .setUri(PLAYLIST_URI)
            .setMimeType(MimeTypes.APPLICATION_M3U8)
            .build(),
    )

    companion object {
        /// PLAYLIST_URI is the media item's URI: the only URL the player is ever
        /// given. The playlist's own URIs resolve against it.
        val PLAYLIST_URI: Uri = Uri.parse("$WAFFLE_MEDIA_SCHEME://demo/playlist.m3u8")

        /// open copies the bundled fixture out of the APK if it is not in the
        /// cache yet and opens it through the core. Every call blocks (the copy
        /// and the core's file reads and hashing), so the caller runs it off the
        /// main thread.
        fun open(context: Context): EncryptedDemoMedia {
            val fixture = ensureFixture(context)
            val record = File(fixture, RECORD_ASSET).readBytes()
            val source = Mobile.openEncryptedMedia(
                record,
                File(fixture, BLOB_ASSET_DIR).absolutePath,
                Mobile.demoMediaKey(),
            )
            val playlist = buildPlaylist(source)
            Log.i(
                TAG,
                "opened the demo: ${source.segmentCount()} segments, " +
                    "${source.durationMs()} ms, playlist ${playlist.toByteArray().size} bytes",
            )
            return EncryptedDemoMedia(source, playlist)
        }
    }
}

/// The local playlist over a record's own segments, exactly as spec/media.md
/// § "The local playlist" describes it: one EXTINF per segment in play order,
/// the init as EXT-X-MAP, and ENDLIST so the player knows it is not live.
internal fun buildPlaylist(source: MediaSource): String {
    val count = source.segmentCount().toInt()
    var longestMs = 0L
    for (i in 0 until count) {
        longestMs = maxOf(longestMs, source.segmentDurationMs(i.toLong()))
    }
    return buildString {
        appendLine("#EXTM3U")
        appendLine("#EXT-X-VERSION:7")
        // The longest segment, rounded up to a whole second.
        appendLine("#EXT-X-TARGETDURATION:${(longestMs + 999L) / 1000L}")
        appendLine("#EXT-X-MEDIA-SEQUENCE:0")
        appendLine("#EXT-X-PLAYLIST-TYPE:VOD")
        appendLine("#EXT-X-MAP:URI=\"$INIT_NAME\"")
        for (i in 0 until count) {
            val seconds = source.segmentDurationMs(i.toLong()) / 1000.0
            appendLine("#EXTINF:${String.format(Locale.ROOT, "%.3f", seconds)},")
            appendLine(segmentName(i))
        }
        appendLine("#EXT-X-ENDLIST")
    }
}

private const val INIT_NAME = "init.mp4"

private fun segmentName(index: Int): String = "seg$index.m4s"

private val SEGMENT_NAME = Regex("""^seg(\d+)\.m4s$""")

/// MediasPartOf maps a URI in the playlist back to the thing the core answers.
/// Relative URIs are resolved by Media3 before they arrive, so the path is what
/// identifies the part; anything else is a player bug, not a segment.
private fun partOf(uri: Uri): MediasPart {
    val name = uri.path.orEmpty().trimStart('/')
    return when {
        name == "playlist.m3u8" -> MediasPart.Playlist
        name == INIT_NAME -> MediasPart.Init
        else -> SEGMENT_NAME.find(name)?.groupValues?.get(1)?.toIntOrNull()
            ?.let(MediasPart::Segment)
            ?: throw IOException("waffle-media: not a part of the playlist: $uri")
    }
}

/// EncryptedMediaDataSource answers the playlist's URIs from the core. Media3
/// opens it on its loader threads, never the main thread, so each call is free
/// to decrypt: init and one segment are small, and the bytes of a request live
/// only as long as that request. Nothing decrypted ever reaches the disk.
private class EncryptedMediaDataSource(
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
        // A decrypt or hash failure is the core saying the bytes are not the
        // record's: the player reports it as a playback error, so it becomes an
        // IOException here with the core's message kept.
        bytes = try {
            when (part) {
                MediasPart.Playlist -> playlist
                MediasPart.Init -> source.codecInit()
                is MediasPart.Segment -> source.segment(part.index.toLong())
            }
        } catch (e: Exception) {
            throw IOException("waffle-media: ${dataSpec.uri}: ${e.message}", e)
        }
        if (dataSpec.position > bytes.size) {
            throw IOException("waffle-media: ${dataSpec.uri}: position ${dataSpec.position} is past ${bytes.size} bytes")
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
        // Drop the reference rather than wait for the next open: this is the
        // last moment the decrypted bytes are needed.
        bytes = EMPTY_BYTES
        windowStart = 0
        windowLength = 0L
        transferEnded()
    }

    private companion object {
        val EMPTY_BYTES = ByteArray(0)
    }
}

private class EncryptedMediaDataSourceFactory(
    private val source: MediaSource,
    private val playlist: ByteArray,
) : DataSource.Factory {
    override fun createDataSource(): DataSource = EncryptedMediaDataSource(source, playlist)
}

// Where the fixture is mounted in the APK (android/app/build.gradle.kts): the
// committed folder itself is an assets root, so record.json and blobs/ are at
// the asset root.
private const val RECORD_ASSET = "record.json"
private const val BLOB_ASSET_DIR = "blobs"

/// Where the copied fixture lives under cacheDir, and the marker that says the
/// copy finished. The directory holds only sealed bytes: the record's JSON and
/// one file per blob, which is what the core reads.
private const val FIXTURE_DIR = "demo-encrypted"
private const val COMPLETE_MARKER = ".complete"

/// ensureFixture copies the bundled demo out of the APK's assets once and
/// returns the directory the core opens. A copy that did not finish has no
/// marker, so it is thrown away and made again rather than handed to the core.
private fun ensureFixture(context: Context): File {
    val target = File(context.cacheDir, FIXTURE_DIR)
    if (File(target, COMPLETE_MARKER).isFile) return target
    target.deleteRecursively()
    target.mkdirs()
    val assets = context.assets
    copyAsset(assets, RECORD_ASSET, File(target, RECORD_ASSET))
    val blobDir = File(target, BLOB_ASSET_DIR).apply { mkdirs() }
    assets.list(BLOB_ASSET_DIR).orEmpty().forEach { name ->
        copyAsset(assets, "$BLOB_ASSET_DIR/$name", File(blobDir, name))
    }
    File(target, COMPLETE_MARKER).writeText("")
    return target
}

private fun copyAsset(assets: AssetManager, asset: String, target: File) {
    assets.open(asset).use { input -> target.outputStream().use { output -> input.copyTo(output) } }
}
