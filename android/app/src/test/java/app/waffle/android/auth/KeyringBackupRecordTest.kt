package app.waffle.android.auth

import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

class KeyringBackupRecordTest {
    private val record = KeyringBackupRecord(
        did = "did:plc:abcdefghijklmnopqrstuvwx",
        backupJson = """{"type":"app.sippy.temp.keyBackup","cipher":"x"}""".toByteArray(),
        recoveryKey = ByteArray(32) { (it + 1).toByte() },
    )

    @Test
    fun roundTripsThroughJson() {
        val decoded = KeyringBackupRecord.fromJson(record.toJson())
        assertEquals(record, decoded)
    }

    @Test
    fun rejectsUnsupportedVersion() {
        val raw = record.toJson().replace("\"version\":1", "\"version\":2")
        assertThrows(IllegalArgumentException::class.java) { KeyringBackupRecord.fromJson(raw) }
    }

    @Test
    fun rejectsBlankDid() {
        val raw = record.toJson().replace(record.did, "   ")
        assertThrows(IllegalArgumentException::class.java) { KeyringBackupRecord.fromJson(raw) }
    }
}
