package app.waffle.android.data

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class KeyBackupDetectionTest {
    @Test
    fun recognizesConfirmedMissingKeyBackupErrorsOnly() {
        assertTrue(isKeyBackupNotFoundError(Exception("waffle: keyBackup: not found")))
        assertTrue(
            isKeyBackupNotFoundError(
                Exception("waffle: get keyBackup: spaces: xrpc request failed with status 404"),
            ),
        )
        assertTrue(isKeyBackupNotFoundError(Exception("waffle: get keyBackup: RecordNotFound")))
        assertFalse(
            isKeyBackupNotFoundError(
                Exception("waffle: get keyBackup: spaces: xrpc request failed with status 500"),
            ),
        )
        assertFalse(isKeyBackupNotFoundError(Exception("network: host not found")))
        assertFalse(isKeyBackupNotFoundError(Exception("waffle: personal space credential: not found")))
    }
}
