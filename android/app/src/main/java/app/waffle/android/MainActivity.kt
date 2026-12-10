package app.waffle.android

import android.content.Intent
import android.net.Uri
import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.browser.customtabs.CustomTabsIntent
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import app.waffle.android.auth.AuthUiState
import app.waffle.android.auth.AuthViewModel
import app.waffle.android.auth.OAuthConfig
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.ui.SignedInNav
import app.waffle.android.ui.SignedOutNav
import app.waffle.android.ui.theme.WaffleTheme

class MainActivity : ComponentActivity() {
    private val viewModel: AuthViewModel by viewModels()
    private val preferences: Preferences by lazy { (application as WaffleApplication).preferences }
    private val store: WaffleStore by lazy { (application as WaffleApplication).store }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        setContent {
            val state by viewModel.state.collectAsState()
            WaffleTheme {
                WaffleApp(
                    state = state,
                    store = store,
                    preferences = preferences,
                    onSignIn = viewModel::signIn,
                    onSignOut = viewModel::signOut,
                    onOpenUrl = ::openCustomTab,
                )
            }
            // The authorize URL is opened once it arrives, from the Activity so
            // the Custom Tab joins this task.
            LaunchedEffect(state.authorizeUrl) {
                state.authorizeUrl?.let { url ->
                    viewModel.urlOpened()
                    openCustomTab(url)
                }
            }
        }
        handleCallback(intent)
    }

    // Returning to the foreground reloads the screens; on a new day the store
    // reseeds the demo data first, so the app never shows yesterday's waffles.
    override fun onStart() {
        super.onStart()
        store.refresh()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleCallback(intent)
    }

    // handleCallback passes an app-link callback to the core, which is the only
    // place that decides whether it is acceptable (spec §3).
    private fun handleCallback(intent: Intent?) {
        val uri = intent?.data ?: return
        val redirect = Uri.parse(OAuthConfig.REDIRECT_URI)
        if (uri.scheme != redirect.scheme || uri.host != redirect.host || uri.path != redirect.path) return
        viewModel.onCallback(uri.toString())
    }

    // openCustomTab uses the system browser, never an embedded WebView, so the
    // PDS login page and a provider's sign-up page keep their own origin and the
    // user sees the real URL.
    private fun openCustomTab(url: String) {
        CustomTabsIntent.Builder()
            .setShowTitle(true)
            .build()
            .launchUrl(this, Uri.parse(url))
    }
}

// WaffleApp picks the signed-out or signed-in graph from the auth state: a null
// did means onboarding, a did means the two tabs. The store and preferences are
// passed in so previews never touch the Application.
@Composable
fun WaffleApp(
    state: AuthUiState,
    store: WaffleStore,
    preferences: Preferences,
    onSignIn: (String) -> Unit,
    onSignOut: () -> Unit,
    onOpenUrl: (String) -> Unit,
) {
    // The session decides whose cache the screens read: opening the core client
    // and seeding it run off the main thread inside the store.
    LaunchedEffect(state.did) { store.start(state.did) }
    Surface(Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
        when {
            !state.loaded -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                CircularProgressIndicator()
            }
            state.did != null -> SignedInNav(
                store = store,
                preferences = preferences,
                pdsUrl = state.pdsUrl,
                busy = state.busy,
                notice = state.notice,
                onSignOut = onSignOut,
            )
            else -> SignedOutNav(
                busy = state.busy,
                notice = state.notice,
                onSignIn = onSignIn,
                onOpenUrl = onOpenUrl,
            )
        }
    }
}
