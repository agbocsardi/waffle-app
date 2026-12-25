package app.waffle.android.data

import java.io.File
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class AvatarResolutionTest {
    @Test
    fun keepExistingSendsNoBytesSoCorePreservesPublishedAvatar() {
        val resolved = resolveAvatarForSave(
            change = AvatarChange.KeepExisting(
                remoteAvatarCid = "bafkreiexisting",
                localPhotoPath = null,
                localMatchesRemoteCid = false,
            ),
            encodeLocal = { error("should not encode local photo for keep-existing") },
        )
        assertTrue(resolved.bytes.isEmpty())
        assertEquals("", resolved.mime)
    }

    @Test
    fun keepExistingPreservesUnknownRemoteAvatarAfterBlueskyFallback() {
        val resolved = resolveAvatarForSave(
            change = AvatarChange.KeepExisting(
                remoteAvatarCid = "",
                localPhotoPath = "/tmp/stale-avatar.jpg",
                localMatchesRemoteCid = false,
            ),
            encodeLocal = { error("must not upload a stale local avatar when keeping existing") },
        )
        assertTrue(resolved.bytes.isEmpty())
        assertEquals("", resolved.mime)
    }

    @Test
    fun explicitRemoveClearsAvatar() {
        val resolved = resolveAvatarForSave(
            change = AvatarChange.Remove,
            encodeLocal = { error("should not encode local") },
        )
        assertTrue(resolved.bytes.isEmpty())
        assertEquals("", resolved.mime)
    }

    @Test
    fun replaceUsesLocalPhoto() {
        val tmp = File.createTempFile("avatar-", ".jpg")
        try {
            val expected = byteArrayOf(1, 2, 3)
            val resolved = resolveAvatarForSave(
                change = AvatarChange.Replace(tmp.absolutePath),
                encodeLocal = { path ->
                    assertEquals(tmp.absolutePath, path)
                    ResolvedAvatar(expected, "image/jpeg")
                },
            )
            assertArrayEquals(expected, resolved.bytes)
            assertEquals("image/jpeg", resolved.mime)
        } finally {
            tmp.delete()
        }
    }
}
