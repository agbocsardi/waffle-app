package app.waffle.android.data

import android.content.Context
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import androidx.compose.runtime.Immutable
import app.waffle.android.WaffleApplication
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeystoreSigner
import app.waffle.android.auth.SessionRecord
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Profile
import app.waffle.core.mobile.ProfileClient
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.net.URLEncoder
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

/// Explicit avatar intent on profile save so saving displayName or timeZone
/// never silently wipes a published avatar when no local photo file exists.
sealed interface AvatarChange {
    data class KeepExisting(
        val remoteAvatarCid: String,
        val localPhotoPath: String?,
        val localMatchesRemoteCid: Boolean = false,
    ) : AvatarChange

    data class Replace(val localPhotoPath: String) : AvatarChange

    data object Remove : AvatarChange
}

internal data class ResolvedAvatar(val bytes: ByteArray, val mime: String)

internal fun resolveAvatarForSave(
    change: AvatarChange,
    encodeLocal: (String) -> ResolvedAvatar,
    fetchVerifiedRemote: (String) -> ResolvedAvatar?,
): ResolvedAvatar = when (change) {
    AvatarChange.Remove -> ResolvedAvatar(ByteArray(0), "")
    is AvatarChange.Replace -> encodeLocal(change.localPhotoPath)
    is AvatarChange.KeepExisting -> {
        val local = change.localPhotoPath?.takeIf { it.isNotBlank() && File(it).isFile }
        when {
            change.remoteAvatarCid.isNotBlank() -> {
                if (local != null && change.localMatchesRemoteCid) {
                    encodeLocal(local)
                } else {
                    fetchVerifiedRemote(change.remoteAvatarCid)
                        ?: throw IllegalStateException(
                            "Could not load your current profile photo; try again before saving so your photo isn’t removed.",
                        )
                }
            }
            local != null -> encodeLocal(local)
            else -> ResolvedAvatar(ByteArray(0), "")
        }
    }
}

// ProfileRepository wraps the core's ProfileClient for public Sippy profile
// fetch/save and opt-in Bluesky import preview. All calls run on Dispatchers.IO.
class ProfileRepository(
    context: Context,
    private val authRepository: AuthRepository? = (context.applicationContext as? WaffleApplication)?.authRepository,
) {
    private val appContext = context.applicationContext
    private val coreSetup = appContext as? WaffleApplication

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

    /// Downloads the user's published avatar blob from their PDS, verifies its
    /// raw CID against expectedCid, and caches it in the account's profile dir.
    suspend fun cacheRemoteAvatar(pdsUrl: String, did: String, expectedCid: String): Result<File> =
        withContext(Dispatchers.IO) {
            runCatching {
                val resolved = downloadVerifiedAvatar(pdsUrl, did, expectedCid)
                    ?: error("Could not download verified profile photo.")
                val dir = AccountScope.profileDir(appContext.filesDir, did).apply { mkdirs() }
                val ext = if (resolved.mime == "image/png") "png" else "jpg"
                val target = File(dir, "avatar-$expectedCid.$ext")
                val tmp = File(dir, "${target.name}.tmp")
                FileOutputStream(tmp).use { out ->
                    out.write(resolved.bytes)
                    out.fd.sync()
                }
                if (!tmp.renameTo(target)) {
                    target.delete()
                    if (!tmp.renameTo(target)) {
                        tmp.delete()
                        error("Could not cache profile photo.")
                    }
                }
                target
            }
        }

    suspend fun saveProfile(
        session: SessionRecord,
        displayName: String,
        timeZone: String,
        avatarChange: AvatarChange,
    ): Result<ProfileData> = withContext(Dispatchers.IO) {
        runCatching {
            // Core's ProfileClient.SaveProfile does not refresh tokens itself;
            // route through AuthRepository's single refresh gate first and
            // refuse to proceed with a stale/signed-out session.
            val freshSession = if (authRepository != null) {
                authRepository.ensureFreshSession(session.did, session.keyAlias)
                    ?: throw IllegalStateException("Session is no longer active. Sign in again.")
            } else {
                session
            }
            val signer = KeystoreSigner.open(freshSession.keyAlias)
            val resolved = resolveAvatarForSave(
                change = avatarChange,
                encodeLocal = ::encodeLocalAvatar,
                fetchVerifiedRemote = { cid ->
                    downloadVerifiedAvatar(freshSession.pdsUrl, freshSession.did, cid)
                },
            )
            client().saveProfile(
                freshSession.toCoreSession(),
                signer,
                displayName,
                timeZone,
                resolved.bytes,
                resolved.mime,
            ).toData()
        }
    }

    private fun downloadVerifiedAvatar(pdsUrl: String, did: String, expectedCid: String): ResolvedAvatar? {
        val base = pdsUrl.trimEnd('/')
        if (!base.startsWith("https://") || expectedCid.isBlank()) return null
        val encodedDid = URLEncoder.encode(did, "UTF-8")
        val encodedCid = URLEncoder.encode(expectedCid, "UTF-8")
        val conn = URL("$base/xrpc/com.atproto.sync.getBlob?did=$encodedDid&cid=$encodedCid")
            .openConnection() as HttpURLConnection
        return try {
            conn.requestMethod = "GET"
            conn.connectTimeout = 15_000
            conn.readTimeout = 30_000
            if (conn.responseCode !in 200..299) return null
            val bytes = conn.inputStream.use { input ->
                val out = ByteArrayOutputStream()
                val buf = ByteArray(16 * 1024)
                var total = 0
                while (true) {
                    val read = input.read(buf)
                    if (read <= 0) break
                    total += read
                    if (total > MAX_AVATAR_BYTES) return null
                    out.write(buf, 0, read)
                }
                out.toByteArray()
            }
            if (bytes.isEmpty()) return null
            if (Mobile.cidForRaw(bytes) != expectedCid) return null
            val mime = when {
                isJpeg(bytes) -> "image/jpeg"
                isPng(bytes) -> "image/png"
                else -> return null
            }
            ResolvedAvatar(bytes, mime)
        } catch (_: Exception) {
            null
        } finally {
            conn.disconnect()
        }
    }

    private fun encodeLocalAvatar(photoPath: String): ResolvedAvatar {
        val file = File(photoPath)
        require(file.isFile) { "Selected profile photo is missing." }
        val raw = file.readBytes()
        require(raw.isNotEmpty()) { "Selected profile photo is empty." }
        if (raw.size <= MAX_AVATAR_BYTES && isJpeg(raw)) {
            return ResolvedAvatar(raw, "image/jpeg")
        }
        if (raw.size <= MAX_AVATAR_BYTES && isPng(raw)) {
            return ResolvedAvatar(raw, "image/png")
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
                        return ResolvedAvatar(bytes, "image/jpeg")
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
