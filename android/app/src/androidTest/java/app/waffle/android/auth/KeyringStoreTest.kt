package app.waffle.android.auth

import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import app.waffle.android.data.AccountScope
import java.io.File
import java.util.Base64
import java.util.UUID
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith

@RunWith(AndroidJUnit4::class)
class KeyringStoreTest {
    private val root = File(
        ApplicationProvider.getApplicationContext<android.app.Application>().cacheDir,
        "keyring-store-" + UUID.randomUUID(),
    )
    private val didA = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
    private val didB = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"

    @After
    fun cleanUp() {
        root.deleteRecursively()
    }

    @Test
    fun generatesPersistsAndReloadsPerAccountKeyring() {
        val store = KeyringStore(root)
        assertFalse(store.hasLocalKeyring(didA))

        val first = store.createNew(didA)
        val firstKeyId = first.activeKeyID()
        assertTrue(firstKeyId.isNotBlank())
        assertTrue(store.hasLocalKeyring(didA))

        // Ciphertext on disk must not expose the DID or key backup JSON in plaintext.
        val raw = AccountScope.keyringFile(root, didA).readBytes().decodeToString()
        assertFalse(raw.contains(didA))
        assertFalse(raw.contains("backupJson"))

        val reloaded = store.loadExisting(didA)
        assertEquals(firstKeyId, reloaded.activeKeyID())

        // A second account gets its own distinct keyring.
        val other = store.createNew(didB)
        assertNotEquals(firstKeyId, other.activeKeyID())
    }

    @Test
    fun recoversFromRemoteBackupAndRecoveryKeyText() {
        val store = KeyringStore(root)
        val kr = store.createNew(didA)
        val before = kr.activeKeyID()
        val backup = kr.sealBackupWithRecovery(didA)
        val recoveryText = Base64.getEncoder().encodeToString(backup.getRecoveryKey())

        store.delete(didA)
        assertFalse(store.hasLocalKeyring(didA))
        // Missing local keyring must not silently look like an empty one.
        assertTrue(runCatching { store.loadExisting(didA) }.isFailure)

        val restored = store.restoreWithRecoveryKeyText(didA, recoveryText, backup.getBackupJSON())
        assertEquals(before, restored.activeKeyID())
        assertEquals(before, store.loadExisting(didA).activeKeyID())
        assertEquals(recoveryText, store.recoveryKeyText(didA))
        assertTrue(store.backupJsonForPublish(didA)?.isNotEmpty() == true)
    }

    @Test
    fun rotatesAndRecoversWithPassphrase() {
        val store = KeyringStore(root)
        val kr = store.createNew(didA)
        val before = kr.activeKeyID()

        store.rotateAndSave(kr, didA)
        val after = kr.activeKeyID()
        assertNotEquals(before, after)
        assertEquals(after, store.loadExisting(didA).activeKeyID())

        val sealed = store.sealPassphraseBackup(kr, didA, "correct horse battery staple")
        store.delete(didA)
        assertFalse(store.hasLocalKeyring(didA))

        val restored = store.restoreWithPassphrase(didA, "correct horse battery staple", sealed)
        assertEquals(after, restored.activeKeyID())
        assertTrue(store.hasLocalKeyring(didA))
    }
}
