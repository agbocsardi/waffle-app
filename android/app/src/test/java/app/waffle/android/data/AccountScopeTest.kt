package app.waffle.android.data

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class AccountScopeTest {
    private val root = File("/tmp/sippy-account-scope-test")
    private val didA = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
    private val didB = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"

    @Test
    fun accountKeyIsDeterministicAndFilesystemSafe() {
        val key1 = AccountScope.accountKey(didA)
        val key2 = AccountScope.accountKey(didA)
        assertEquals(key1, key2)
        assertEquals(64, key1.length)
        assertTrue(key1.all { it in '0'..'9' || it in 'a'..'f' })
        assertFalse(key1.contains(':'))
        assertFalse(key1.contains('/'))
    }

    @Test
    fun differentAccountsGetIsolatedCacheKeyringAndStagingPaths() {
        assertNotEquals(AccountScope.accountKey(didA), AccountScope.accountKey(didB))
        assertNotEquals(AccountScope.cacheDir(root, didA), AccountScope.cacheDir(root, didB))
        assertNotEquals(AccountScope.cacheDir(root, didA), AccountScope.demoCacheDir(root))
        assertNotEquals(AccountScope.keyringFile(root, didA), AccountScope.keyringFile(root, didB))
        assertNotEquals(AccountScope.stagingDir(root, didA, "job"), AccountScope.stagingDir(root, didB, "job"))
        assertNotEquals(AccountScope.profileDir(root, didA), AccountScope.profileDir(root, didB))
        assertNotEquals(AccountScope.profileDir(root, didA), AccountScope.profileDir(root, null))
    }

    @Test
    fun rejectsBlankDid() {
        assertThrows(IllegalArgumentException::class.java) { AccountScope.accountKey("   ") }
    }
}
