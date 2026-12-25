package app.waffle.android.data

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import androidx.compose.runtime.Immutable
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.auth.SessionRecord
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Profile
import app.waffle.core.mobile.ProfileClient
import java.io.ByteArrayOutputStream
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

@Immutable
data class ProfileData(
    val did: String,
    val handle: String,
    val displayName: String,
    val timeZone: String,
    val avatarCid: String,
    val avatarUrl: String,
    val updatedAtMs: Long,
    val fromBluesky: Boolean,
)

// ProfileRepository wraps the core's ProfileClient for public Sippy profile
// fetch/save and opt-in Bluesky import preview. All calls run on Dispatchers.IO.
class ProfileRepository(context: Context) {
    private val coreSetup = context.applicationContext as? WaffleApplication

    @Volatile
    private var client: ProfileClient? = null

    private fun client(): ProfileClient = client ?: synchronized(this) {
        client ?: run {
            coreSetup?.awaitCoreSetup()
            Mobile.newProfileClient()
        }.also { client = it }
    }

    suspend fun fetchProfile(did: String): Result<ProfileData> = withContext(Dispatchers.IO) {
        runCatching { client().fetchProfile(did).toData() }
    }

    suspend fun previewBlueskyImport(actor: String): Result<ProfileData> = withContext(Dispatchers.IO) {
        runCatching { client().previewBlueskyImport(actor).toData() }
    }

    suspend fun saveProfile(
        session: SessionRecord,
        displayName: String,
        timeZone: String,
        avatarPhotoPath: String?,
    ): Result<ProfileData> = withContext(Dispatchers.IO) {
        runCatching {
            val signer = KeystoreSigner.open(session.keyAlias)
            val (avatarBytes, avatarMime) = encodeAvatar(avatarPhotoPath)
            client().saveProfile(
                session.toCoreSession(),
                signer,
                displayName,
                timeZone,
                avatarBytes,
                avatarMime,
            ).toData()
        }
    }

    private fun encodeAvatar(photoPath: String?): Pair<ByteArray, String> {
        if (photoPath.isNullOrBlank()) return ByteArray(0) to ""
        val file = File(photoPath)
        if (!file.isFile) return ByteArray(0) to ""
        val raw = file.readBytes()
        if (raw.isEmpty()) return ByteArray(0) to ""
        if (raw.size <= MAX_AVATAR_BYTES && isJpeg(raw)) {
            return raw to "image/jpeg"
        }
        if (raw.size <= MAX_AVATAR_BYTES && isPng(raw)) {
            return raw to "image/png"
        }
        val decoded = BitmapFactory.decodeByteArray(raw, 0, raw.size)
            ?: error("Could not decode profile photo")
        try {
            val scaled = scaleDown(decoded, MAX_AVATAR_DIMENSION)
            try {
                var quality = 88
                while (quality >= 40) {
                    val out = ByteArrayOutputStream()
                    scaled.compress(Bitmap.CompressFormat.JPEG, quality, out)
                    val bytes = out.toByteArray()
                    if (bytes.size <= MAX_AVATAR_BYTES) {
                        return bytes to "image/jpeg"
                    }
                    quality -= 12
                }
                error("Profile photo is too large to upload")
            } finally {
                if (scaled !== decoded) scaled.recycle()
            }
        } finally {
            decoded.recycle()
        }
    }

    private fun scaleDown(bitmap: Bitmap, maxDim: Int): Bitmap {
        val w = bitmap.width
        val h = bitmap.height
        if (w <= maxDim && h <= maxDim) return bitmap
        val ratio = maxDim.toFloat() / maxOf(w, h).toFloat()
        return Bitmap.createScaledBitmap(
            bitmap,
            (w * ratio).toInt().coerceAtLeast(1),
            (h * ratio).toInt().coerceAtLeast(1),
            true,
        )
    }

    private fun isJpeg(bytes: ByteArray): Boolean =
        bytes.size >= 3 && bytes[0] == 0xFF.toByte() && bytes[1] == 0xD8.toByte() && bytes[2] == 0xFF.toByte()

    private fun isPng(bytes: ByteArray): Boolean =
        bytes.size >= 8 &&
            bytes[0] == 0x89.toByte() && bytes[1] == 0x50.toByte() &&
            bytes[2] == 0x4E.toByte() && bytes[3] == 0x47.toByte()

    private fun Profile.toData(): ProfileData = ProfileData(
        did = getDID(),
        handle = getHandle(),
        displayName = getDisplayName(),
        timeZone = getTimeZone(),
        avatarCid = getAvatarCID(),
        avatarUrl = getAvatarURL(),
        updatedAtMs = getUpdatedAtMs(),
        fromBluesky = getFromBluesky(),
    )

    companion object {
        const val MAX_AVATAR_BYTES = 1_000_000
        private const val MAX_AVATAR_DIMENSION = 1024
    }
}
