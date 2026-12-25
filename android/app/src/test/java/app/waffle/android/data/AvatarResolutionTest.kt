package app.waffle.android.data

import java.io.File
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class AvatarResolutionTest {
    @Test
    fun keepExistingWithRemoteCidPreservesPublishedAvatarWhenLocalMissing() {
        val expectedBytes = byteArrayOf(0xFF.toByte(), 0xD8.toByte(), 0xFF.toByte(), 0x01)
        val resolved = resolveAvatarForSave(
            change = AvatarChange.KeepExisting(remoteAvatarCid = "bafkreiexisting", localPhotoPath = null),
            encodeLocal = { error("should not encode local") },
            fetchVerifiedRemote = { cid ->
                assertEquals("bafkreiexisting", cid)
                ResolvedAvatar(expectedBytes, "image/jpeg")
            },
        )
        assertArrayEquals(expectedBytes, resolved.bytes)
        assertEquals("image/jpeg", resolved.mime)
    }

    @Test
    fun keepExistingRefusesSilentWipeWhenRemoteAvatarCannotBeFetched() {
        assertThrows(IllegalStateException::class.java) {
            resolveAvatarForSave(
                change = AvatarChange.KeepExisting(remoteAvatarCid = "bafkreiexisting", localPhotoPath = null),
                encodeLocal = { error("should not encode local") },
                fetchVerifiedRemote = { null },
            )
        }
    }

    @Test
    fun explicitRemoveClearsAvatar() {
        val resolved = resolveAvatarForSave(
            change = AvatarChange.Remove,
            encodeLocal = { error("should not encode local") },
            fetchVerifiedRemote = { error("should not fetch remote") },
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
                fetchVerifiedRemote = { error("should not fetch remote") },
            )
            assertArrayEquals(expected, resolved.bytes)
        } finally {
            tmp.delete()
        }
    }
}
