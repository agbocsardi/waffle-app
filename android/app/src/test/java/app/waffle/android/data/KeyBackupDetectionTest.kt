package app.waffle.android.data

import app.waffle.android.auth.isUnauthorizedFailure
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

    @Test
    fun unauthorizedFailureClassificationCoversTokenErrors() {
        assertTrue(isUnauthorizedFailure(Exception("spaces: xrpc request failed with status 401")))
        assertTrue(
            isUnauthorizedFailure(
                Exception("spaces: xrpc request failed with status 401 (AuthenticationRequired)"),
            ),
        )
        assertTrue(isUnauthorizedFailure(Exception("oauth: invalid_token")))
        assertFalse(isUnauthorizedFailure(Exception("spaces: xrpc request failed with status 500")))
        assertFalse(isUnauthorizedFailure(Exception("network timeout")))
    }
}
