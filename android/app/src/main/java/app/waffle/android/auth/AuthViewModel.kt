package app.waffle.android.auth

import android.app.Application
import androidx.lifecycle.AndroidViewModel
import androidx.lifecycle.viewModelScope
import app.waffle.android.WaffleApplication
import app.waffle.core.mobile.Mobile
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

// AuthUiState drives the whole app: a null did means the sign-in screen, a did
// and session mean the signed-in tabs. Everything else is an inline notice,
// never a dialog.
data class AuthUiState(
    val loaded: Boolean = false,
    val busy: Boolean = false,
    val did: String? = null,
    val pdsUrl: String? = null,
    val session: SessionRecord? = null,
    val notice: String? = null,
    val authorizeUrl: String? = null,
)

class AuthViewModel(application: Application) : AndroidViewModel(application) {
    private val repo = (application as? WaffleApplication)?.authRepository ?: AuthRepository(application)
    private val _state = MutableStateFlow(AuthUiState())
    val state: StateFlow<AuthUiState> = _state.asStateFlow()
    private var authEpoch = 0L

    init {
        viewModelScope.launch {
            val epoch = authEpoch
            val loaded = repo.loadSession()
            if (epoch != authEpoch) return@launch
            // Reconcile with the persisted store: a background invalidation may
            // have cleared the session while loadSession was suspended in IO.
            val persisted = repo.currentSession()
            val notice = if (loaded.record != null && persisted == null) {
                "That session has ended. Sign in again."
            } else {
                loaded.notice
            }
            _state.update {
                it.copy(
                    loaded = true,
                    did = persisted?.did,
                    pdsUrl = persisted?.pdsUrl,
                    session = persisted,
                    notice = notice,
                )
            }
        }
        // Observe app-wide session events so background WorkManager reauth or
        // SessionCoordinator token rotations update foreground UI immediately.
        viewModelScope.launch {
            repo.events.collect { event ->
                when (event) {
                    is AuthSessionEvent.Rotated -> onSessionRotated(event.record)
                    is AuthSessionEvent.Invalidated -> {
                        val current = _state.value.session
                        val matchesCurrent = current?.did == event.did &&
                            current.keyAlias == event.keyAlias
                        val startupPending = !_state.value.loaded && current == null
                        if (!matchesCurrent && !startupPending) return@collect
                        if (!matchesCurrent && startupPending) {
                            val persisted = repo.currentSession()
                            if (persisted != null &&
                                (persisted.did != event.did || persisted.keyAlias != event.keyAlias)
                            ) {
                                return@collect
                            }
                        }
                        authEpoch++
                        val app = getApplication<Application>() as? WaffleApplication
                        app?.uploadQueueCoordinator?.onSignedOutIfMatching(event.did, event.keyAlias)
                        app?.sessionCoordinatorHolder?.closeIfMatching(event.did, event.keyAlias)
                        _state.update { state ->
                            val session = state.session
                            if (session == null ||
                                (session.did == event.did && session.keyAlias == event.keyAlias)
                            ) {
                                AuthUiState(loaded = true, notice = event.notice)
                            } else {
                                state
                            }
                        }
                    }
                }
            }
        }
    }

    fun signIn(input: String) {
        val handle = input.trim()
        if (handle.isEmpty() || _state.value.busy) return
        _state.update { it.copy(busy = true, notice = null) }
        viewModelScope.launch {
            try {
                val url = repo.startLogin(handle)
                _state.update { it.copy(busy = false, authorizeUrl = url) }
            } catch (e: Exception) {
                _state.update { it.copy(busy = false, notice = failure(e)) }
            }
        }
    }

    // urlOpened drops the authorize URL once the Custom Tab has it, so a
    // recomposition cannot open the browser a second time.
    fun urlOpened() = _state.update { it.copy(authorizeUrl = null) }

    fun onCallback(callbackUrl: String) {
        // A stray callback must not consume the pending record of an attempt
        // that is still starting, nor replace a signed-in session.
        if (_state.value.busy || _state.value.did != null) return
        _state.update { it.copy(busy = true, notice = null, authorizeUrl = null) }
        viewModelScope.launch {
            try {
                val record = repo.completeLogin(callbackUrl)
                _state.update {
                    it.copy(
                        busy = false,
                        did = record.did,
                        pdsUrl = record.pdsUrl,
                        session = record,
                        notice = null,
                    )
                }
            } catch (e: Exception) {
                _state.update { it.copy(busy = false, notice = failure(e)) }
            }
        }
    }

    fun onSessionRotated(record: SessionRecord) {
        _state.update { current ->
            if (current.did != record.did) current
            else current.copy(pdsUrl = record.pdsUrl, session = record)
        }
    }

    fun onReauthRequired(did: String, keyAlias: String) {
        viewModelScope.launch {
            val signedOut = repo.signOutIfMatching(did, keyAlias)
            val current = _state.value.session
            if (signedOut || (current?.did == did && current.keyAlias == keyAlias)) {
                authEpoch++
                val app = getApplication<Application>() as? WaffleApplication
                app?.uploadQueueCoordinator?.onSignedOutIfMatching(did, keyAlias)
                app?.sessionCoordinatorHolder?.closeIfMatching(did, keyAlias)
                _state.update {
                    AuthUiState(
                        loaded = true,
                        notice = "That session has ended. Sign in again.",
                    )
                }
            }
        }
    }

    fun signOut() {
        _state.update { it.copy(busy = true, notice = null) }
        viewModelScope.launch {
            authEpoch++
            val app = getApplication<Application>() as? WaffleApplication
            app?.uploadQueueCoordinator?.onSignedOut()
            app?.sessionCoordinatorHolder?.closeAll()
            repo.signOut()
            _state.update { AuthUiState(loaded = true) }
        }
    }

    // failure turns a core error into one line the user can act on. The core's
    // IsReauthRequired only accepts a core error, so a local failure is kept out
    // of it and reported as-is.
    private fun failure(e: Exception): String = when {
        e is IllegalStateException -> e.message ?: "Sign-in could not continue."
        Mobile.isReauthRequired(e) -> "That session has ended. Sign in again."
        else -> "Sign-in failed: " + (e.message ?: e.javaClass.simpleName)
    }
}
