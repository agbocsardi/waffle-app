package app.waffle.android.auth

import android.content.Context
import android.util.Log
import app.waffle.android.WaffleApplication
import app.waffle.core.mobile.Listener
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.Session as CoreSession
import app.waffle.core.mobile.SessionCoordinator
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

// SessionCoordinatorHolder owns the ONE process-wide per-account Go
// SessionCoordinator shared by WaffleClient, UploadManager, and
// ProfileClient.SaveProfileWithCoordinator so single-use refresh tokens are
// never raced across independent Go clients.
class SessionCoordinatorHolder(
    private val context: Context,
    private val authRepository: AuthRepository,
) {
    private val mutex = Mutex()
    private val refreshMutex = Mutex()
    @Volatile
    private var activeDid: String? = null
    @Volatile
    private var activeKeyAlias: String? = null
    @Volatile
    private var activeRefreshToken: String = ""
    @Volatile
    private var coordinator: SessionCoordinator? = null

    /// True when this holder currently owns the live coordinator for the exact
    /// account + key alias. Safe to read without blocking (used by AuthRepository
    /// to avoid running an independent refresh while live owners exist).
    fun isActiveFor(did: String, keyAlias: String): Boolean =
        activeDid == did && activeKeyAlias == keyAlias && coordinator != null

    /// Returns the shared SessionCoordinator for (session.did, session.keyAlias),
    /// creating it once per active account/keyAlias. Refuses to create or switch
    /// if the persisted session in AuthRepository no longer matches.
    suspend fun acquire(session: SessionRecord): SessionCoordinator? = withContext(Dispatchers.IO) {
        mutex.withLock {
            val persisted = authRepository.currentSession()
            if (persisted == null || persisted.did != session.did || persisted.keyAlias != session.keyAlias) {
                return@withLock null
            }
            if (activeDid == persisted.did && activeKeyAlias == persisted.keyAlias && coordinator != null) {
                return@withLock coordinator
            }
            closeLocked()
            (context.applicationContext as? WaffleApplication)?.awaitCoreSetup()
            // Re-check after waiting for core setup or another coroutine: a
            // sign-out/switch must not leave a coordinator for a dead session.
            val committed = authRepository.currentSession()
            if (committed == null || committed.did != session.did || committed.keyAlias != session.keyAlias) {
                return@withLock null
            }
            val signer = KeystoreSigner.open(committed.keyAlias)
            val keyAlias = committed.keyAlias
            val did = committed.did
            val listener = object : Listener {
                override fun sessionChanged(updated: CoreSession?) {
                    if (updated == null) return
                    // A synthetic expiresAt=-1 copy used only to force a refresh
                    // is never a real rotation and must never be persisted.
                    if (updated.getExpiresAtUnix() < 0L) return
                    val expected = activeRefreshToken
                    val saved = runCatching {
                        runBlocking {
                            authRepository.persistRotatedSession(expected, updated, keyAlias)
                        }
                    }.onFailure {
                        try {
                            Log.w(TAG, "persisting rotated session failed", it)
                        } catch (_: RuntimeException) {
                        }
                    }.getOrNull()
                    if (saved != null && activeDid == did && activeKeyAlias == keyAlias) {
                        activeRefreshToken = saved.refreshToken
                    }
                }

                override fun dataChanged(scope: String?) = Unit
            }
            val created = Mobile.newSessionCoordinator(
                committed.toCoreSession(),
                signer,
                listener,
            )
            activeDid = committed.did
            activeKeyAlias = committed.keyAlias
            activeRefreshToken = committed.refreshToken
            coordinator = created
            created
        }
    }

    /// Returns the currently active SessionCoordinator for (did, keyAlias) if open.
    suspend fun currentFor(did: String, keyAlias: String): SessionCoordinator? =
        withContext(Dispatchers.IO) {
            mutex.withLock {
                if (activeDid == did && activeKeyAlias == keyAlias) coordinator else null
            }
        }

    /// Refreshes the active coordinator's session after the PDS rejected its
    /// access token as invalid_token. If the token was not near expiry,
    /// RefreshIfNeeded alone is a no-op, so temporarily mark the coordinator's
    /// in-memory session copy expired (CAS UpdateSession, without persisting the
    /// synthetic value) and let the coordinator's single OAuth path refresh it.
    /// Returns true only when the coordinator actually adopted a newer session.
    suspend fun refreshRejectedTokenFor(
        did: String,
        keyAlias: String,
        rejectedAccessToken: String? = null,
    ): Boolean = withContext(Dispatchers.IO) {
        refreshMutex.withLock {
            refreshRejectedLocked(did, keyAlias, rejectedAccessToken)
        }
    }

    private suspend fun refreshRejectedLocked(
        did: String,
        keyAlias: String,
        rejectedAccessToken: String?,
    ): Boolean {
        val coord = mutex.withLock {
            if (activeDid == did && activeKeyAlias == keyAlias) coordinator else null
        } ?: return false
        val beforeGeneration = coord.generation()
        coord.refreshIfNeeded()
        if (coord.generation() != beforeGeneration) return true
        val current = coord.session() ?: return false
        if (rejectedAccessToken != null && current.getAccessToken() != rejectedAccessToken) {
            // Another operation already refreshed away from the rejected token.
            return true
        }
        if (current.getRefreshToken().isBlank()) return false
        val expired = expiredCopy(current)
        val updated = coord.updateSession(current.getRefreshToken(), expired)
        val latest = coord.session()
        if (!updated) {
            return latest != null &&
                (latest.getRefreshToken() != current.getRefreshToken() ||
                    latest.getAccessToken() != current.getAccessToken())
        }
        coord.refreshIfNeeded()
        val after = coord.session() ?: return false
        return after.getExpiresAtUnix() >= 0L && (
            after.getRefreshToken() != current.getRefreshToken() ||
                after.getAccessToken() != current.getAccessToken() ||
                after.getExpiresAtUnix() != current.getExpiresAtUnix()
            )
    }

    private fun expiredCopy(source: CoreSession): CoreSession {
        val original = source
        return CoreSession().apply {
            setDID(original.getDID())
            setPDSURL(original.getPDSURL())
            setIssuer(original.getIssuer())
            setClientID(original.getClientID())
            setScope(original.getScope())
            setAccessToken(original.getAccessToken())
            setRefreshToken(original.getRefreshToken())
            setExpiresAtUnix(-1L)
            setDPoPNonce(original.getDPoPNonce())
        }
    }

    /// Closes the active SessionCoordinator unconditionally (sign-out).
    suspend fun closeAll() = withContext(Dispatchers.IO) {
        mutex.withLock { closeLocked() }
    }

    /// Closes the active SessionCoordinator only if it matches (did, keyAlias).
    suspend fun closeIfMatching(did: String, keyAlias: String) = withContext(Dispatchers.IO) {
        mutex.withLock {
            if (activeDid == did && activeKeyAlias == keyAlias) {
                closeLocked()
            }
        }
    }

    private fun closeLocked() {
        val old = coordinator
        coordinator = null
        activeDid = null
        activeKeyAlias = null
        activeRefreshToken = ""
        if (old != null) {
            try {
                old.close()
            } catch (e: Exception) {
                try {
                    Log.w(TAG, "closing SessionCoordinator failed", e)
                } catch (_: RuntimeException) {
                }
            }
        }
    }

    private companion object {
        const val TAG = "SessionCoordinatorHolder"
    }
}
