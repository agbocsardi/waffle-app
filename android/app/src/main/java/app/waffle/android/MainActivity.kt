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
import app.waffle.android.sample.Preferences
import app.waffle.android.sample.SampleStore
import app.waffle.android.ui.SignedInNav
import app.waffle.android.ui.SignedOutNav
import app.waffle.android.ui.theme.WaffleTheme

class MainActivity : ComponentActivity() {
    private val viewModel: AuthViewModel by viewModels()
    private val preferences: Preferences by lazy { (application as WaffleApplication).preferences }
    private val sample: SampleStore by lazy { (application as WaffleApplication).sample }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        setContent {
            val state by viewModel.state.collectAsState()
            WaffleTheme {
                WaffleApp(
                    state = state,
                    store = sample,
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
// did means onboarding, a did means the two tabs. The sample store and
// preferences are passed in so previews never touch the Application.
@Composable
fun WaffleApp(
    state: AuthUiState,
    store: SampleStore,
    preferences: Preferences,
    onSignIn: (String) -> Unit,
    onSignOut: () -> Unit,
    onOpenUrl: (String) -> Unit,
) {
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
