package app.waffle.android.ui.media

import org.junit.Assert.assertTrue
import org.junit.Test

class EncryptedHlsMediaTest {
    @Test
    fun buildsValidVodPlaylistFromSegmentDurations() {
        val playlist = buildHlsPlaylist(listOf(6000L, 6250L, 2100L))
        assertTrue(playlist.contains("#EXTM3U"))
        assertTrue(playlist.contains("#EXT-X-VERSION:7"))
        assertTrue(playlist.contains("#EXT-X-TARGETDURATION:7"))
        assertTrue(playlist.contains("#EXT-X-PLAYLIST-TYPE:VOD"))
        assertTrue(playlist.contains("#EXT-X-MAP:URI=\"init.mp4\""))
        assertTrue(playlist.contains("#EXTINF:6.000,\nseg0.m4s"))
        assertTrue(playlist.contains("#EXTINF:6.250,\nseg1.m4s"))
        assertTrue(playlist.contains("#EXTINF:2.100,\nseg2.m4s"))
        assertTrue(playlist.contains("#EXT-X-ENDLIST"))
    }
}
