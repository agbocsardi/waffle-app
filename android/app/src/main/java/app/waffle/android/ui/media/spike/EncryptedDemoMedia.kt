package app.waffle.android.ui.media.spike

import android.content.Context
import android.content.res.AssetManager
import android.util.Log
import androidx.media3.exoplayer.hls.HlsMediaSource
import app.waffle.android.ui.media.buildHlsPlaylist
import app.waffle.android.ui.media.encryptedHlsMediaSource
import app.waffle.core.mobile.MediaSource
import app.waffle.core.mobile.Mobile
import java.io.File

private const val TAG = "WaffleEncryptedMedia"

/// EncryptedDemoMedia is the demo fixture ready to play: the core's opened
/// MediaSource and the shared HLS MediaSource bridge over it.
internal class EncryptedDemoMedia private constructor(
    private val source: MediaSource,
    val playlist: String,
) {
    fun hlsMediaSource(): HlsMediaSource =
        encryptedHlsMediaSource(source = source, playlist = playlist, uriHost = "demo")

    companion object {
        fun open(context: Context): EncryptedDemoMedia {
            val fixture = ensureFixture(context)
            val record = File(fixture, RECORD_ASSET).readBytes()
            val source = Mobile.openEncryptedMedia(
                record,
                File(fixture, BLOB_ASSET_DIR).absolutePath,
                Mobile.demoMediaKey(),
            )
            val playlist = buildHlsPlaylist(source)
            Log.i(
                TAG,
                "opened the demo: ${source.segmentCount()} segments, " +
                    "${source.durationMs()} ms, playlist ${playlist.toByteArray().size} bytes",
            )
            return EncryptedDemoMedia(source, playlist)
        }
    }
}

private const val RECORD_ASSET = "record.json"
private const val BLOB_ASSET_DIR = "blobs"
private const val FIXTURE_DIR = "demo-encrypted"
private const val COMPLETE_MARKER = ".complete"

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
