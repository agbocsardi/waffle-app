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
        val persisted = authRepository.currentSession()
        if (persisted == null || persisted.did != session.did || persisted.keyAlias != session.keyAlias) {
            return@withContext null
        }
        mutex.withLock {
            if (activeDid == persisted.did && activeKeyAlias == persisted.keyAlias && coordinator != null) {
                return@withLock coordinator
            }
            closeLocked()
            (context.applicationContext as? WaffleApplication)?.awaitCoreSetup()
            val signer = KeystoreSigner.open(persisted.keyAlias)
            val keyAlias = persisted.keyAlias
            val did = persisted.did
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
                persisted.toCoreSession(),
                signer,
                listener,
            )
            activeDid = persisted.did
            activeKeyAlias = persisted.keyAlias
            activeRefreshToken = persisted.refreshToken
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

    /// Refreshes only when the coordinator for (did, keyAlias) is active and
    /// reports whether the coordinator actually rotated the session.
    suspend fun refreshIfNeededFor(did: String, keyAlias: String): Boolean =
        withContext(Dispatchers.IO) {
            val coord = mutex.withLock {
                if (activeDid == did && activeKeyAlias == keyAlias) coordinator else null
            } ?: return@withContext false
            val before = coord.generation()
            coord.refreshIfNeeded()
            coord.generation() != before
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
