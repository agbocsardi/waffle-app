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
