package app.waffle.android.auth

import android.content.Context
import app.waffle.android.WaffleApplication
import app.waffle.core.mobile.Mobile
import app.waffle.core.mobile.OAuthClient
import app.waffle.core.mobile.Session
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

// App-wide session lifecycle events so background workers (WorkManager) and
// foreground UI/AuthViewModel stay synchronized on token rotation and reauth.
sealed interface AuthSessionEvent {
    data class Rotated(val record: SessionRecord) : AuthSessionEvent
    data class Invalidated(val did: String, val keyAlias: String, val notice: String) : AuthSessionEvent
}

// LoadedSession is what the UI needs from an app-start load or a refresh: the
// record, or null once the session is gone, plus a notice to show inline when
// the session survived a failed refresh.
class LoadedSession(val record: SessionRecord?, val notice: String?)

// AuthRepository is the only place the app calls the core's OAuth client. Those
// calls block on network I/O, so every entry point switches to Dispatchers.IO
// and serialises behind one mutex: a refresh token may only be spent once
// (spec §7), and a sign-in attempt owns exactly one key.
class AuthRepository(context: Context) {
    private val store = SessionStore(context.filesDir)
    private val coreSetup = context.applicationContext as? WaffleApplication
    private val mutex = Mutex()
    private var client: OAuthClient? = null
    private val _events = MutableSharedFlow<AuthSessionEvent>(extraBufferCapacity = 16)
    val events: SharedFlow<AuthSessionEvent> = _events.asSharedFlow()

    // startLogin resolves the handle to a PDS, mints the per-login DPoP key and
    // returns the authorize URL to open in a browser. The stored state and the
    // key alias are persisted first, because the callback can arrive in a new
    // process after the PDS killed this one.
    suspend fun startLogin(input: String): String = withContext(Dispatchers.IO) {
        mutex.withLock {
            // An attempt abandoned in the browser leaves its own key behind;
            // drop it before minting the key for this one.
            store.loadPending()?.let { KeystoreSigner.delete(it.keyAlias) }
            store.clearPending()
            val signer = KeystoreSigner.create()
            try {
                val start = client().startLogin(input, signer)
                store.savePending(PendingLogin(start.getStoredState(), signer.alias))
                start.getAuthorizeURL()
            } catch (e: Exception) {
                KeystoreSigner.delete(signer.alias)
                throw e
            }
        }
    }

    // completeLogin hands the callback URL to the core, which checks the state,
    // the issuer and the registered redirect URI (spec §3), and stores the
    // session next to its key handle on success.
    suspend fun completeLogin(callbackUrl: String): SessionRecord = withContext(Dispatchers.IO) {
        mutex.withLock {
            val pending = store.loadPending()
                ?: throw IllegalStateException("No sign-in is waiting for a callback.")
            try {
                val signer = KeystoreSigner.open(pending.keyAlias)
                val record = SessionRecord.fromCore(
                    client().completeLogin(callbackUrl, pending.storedState, signer),
                    pending.keyAlias,
                )
                store.saveSession(record)
                store.clearPending()
                record
            } catch (e: Exception) {
                // A callback is single-use, so any failure ends this attempt:
                // drop its key rather than leave it for a retry that can't work.
                store.clearPending()
                KeystoreSigner.delete(pending.keyAlias)
                throw e
            }
        }
    }

    // signOut follows spec §8: the stored record first, then the key that makes
    // the tokens useless to anyone who reads the device, then in-memory state.
    suspend fun signOut(): Unit = withContext(Dispatchers.IO) {
        mutex.withLock { signOutLocked() }
    }

    suspend fun loadSession(): LoadedSession = withContext(Dispatchers.IO) {
        mutex.withLock { loadLocked() }
    }

    // currentSession reads the persisted session without triggering a refresh.
    suspend fun currentSession(): SessionRecord? = withContext(Dispatchers.IO) {
        mutex.withLock { runCatching { store.loadSession() }.getOrNull() }
    }

    // persistRotatedSession saves a token rotation reported by WaffleClient or
    // UploadManager's Listener.SessionChanged, only when it still matches the
    // active account, key alias, and expected prior refresh token so a stale or
    // out-of-order callback cannot overwrite a newer token or another account.
    suspend fun persistRotatedSession(
        expectedRefreshToken: String,
        updated: Session,
        keyAlias: String,
    ): SessionRecord? = withContext(Dispatchers.IO) {
        mutex.withLock {
            val existing = runCatching { store.loadSession() }.getOrNull() ?: return@withLock null
            if (existing.did != updated.getDID() || existing.keyAlias != keyAlias) {
                return@withLock null
            }
            if (expectedRefreshToken.isNotBlank() &&
                existing.refreshToken != expectedRefreshToken &&
                existing.refreshToken != updated.getRefreshToken()
            ) {
                return@withLock null
            }
            val rotated = SessionRecord.fromCore(updated, keyAlias)
            store.saveSession(rotated)
            _events.tryEmit(AuthSessionEvent.Rotated(rotated))
            rotated
        }
    }

    // signOutIfMatching drops the stored session only if both did and keyAlias
    // still match the active account, so a late reauth error from a closed
    // client or previous login of the same DID cannot sign out a fresh login.
    // Emits AuthSessionEvent.Invalidated so foreground UI/WaffleStore tear down
    // immediately even when triggered from background WorkManager.
    suspend fun signOutIfMatching(did: String, keyAlias: String): Boolean =
        withContext(Dispatchers.IO) {
            val signedOut = mutex.withLock {
                val existing = runCatching { store.loadSession() }.getOrNull() ?: return@withLock false
                if (existing.did != did || existing.keyAlias != keyAlias) return@withLock false
                signOutLocked()
                true
            }
            if (signedOut) {
                _events.tryEmit(AuthSessionEvent.Invalidated(did, keyAlias, REAUTH_NOTICE))
            }
            signedOut
        }

    // loadLocked is the spec §7 rule in one place: refresh ahead of expiry so a
    // request never fails on an expired token, keep the session through any
    // other failure, and sign out only when the core calls the grant dead.
    private fun loadLocked(): LoadedSession {
        // An unreadable record (corrupt file, or one written by a newer version)
        // cannot be repaired, and its tokens are unusable anyway: start signed out.
        val record = runCatching { store.loadSession() }.getOrNull()
        val pending = runCatching { store.loadPending() }.getOrNull()
        KeystoreSigner.deleteUnreferenced(setOfNotNull(record?.keyAlias, pending?.keyAlias))
        if (record == null) return LoadedSession(null, null)
        if (record.expiresAtUnix - nowSeconds() > REFRESH_AHEAD_SECONDS) {
            return LoadedSession(record, null)
        }
        // Once a process-wide SessionCoordinator owns this account, it is the
        // only refresh authority; never spend the same refresh token here.
        if (coreSetup?.sessionCoordinatorHolder?.isActiveFor(record.did, record.keyAlias) == true) {
            return LoadedSession(record, null)
        }
        val signer = try {
            KeystoreSigner.open(record.keyAlias)
        } catch (e: IllegalStateException) {
            // The keystore entry is gone, so nothing stored here can be signed.
            signOutLocked()
            return LoadedSession(null, null)
        }
        return try {
            val refreshed = SessionRecord.fromCore(
                client().refresh(record.toCoreSession(), signer),
                record.keyAlias,
            )
            store.saveSession(refreshed)
            LoadedSession(refreshed, null)
        } catch (e: Exception) {
            if (Mobile.isReauthRequired(e)) {
                signOutLocked()
                LoadedSession(null, REAUTH_NOTICE)
            } else {
                LoadedSession(record, REFRESH_NOTICE)
            }
        }
    }

    private fun signOutLocked() {
        val record = store.loadSession()
        store.clearSession()
        store.clearPending()
        record?.let { KeystoreSigner.delete(it.keyAlias) }
        client = null
    }

    // The core reads the dev network and DNS servers when it builds a client,
    // and the app installs them off the main thread at launch, so the first
    // client waits for that setup (WaffleApplication).
    private fun client(): OAuthClient = client ?: run {
        coreSetup?.awaitCoreSetup()
        Mobile.newOAuthClientWithScope(OAuthConfig.CLIENT_ID, OAuthConfig.REDIRECT_URI, OAuthConfig.SCOPE)
    }.also { client = it }

    private fun nowSeconds(): Long = System.currentTimeMillis() / 1000

    private companion object {
        // Refresh five minutes early: access tokens live under 30 minutes, and a
        // quiet moment at launch is a better time to spend a refresh token than
        // the middle of a user action.
        const val REFRESH_AHEAD_SECONDS = 300L
        const val REAUTH_NOTICE = "That session has ended. Sign in again."
        const val REFRESH_NOTICE = "Can't reach your PDS to refresh right now."
    }
}
