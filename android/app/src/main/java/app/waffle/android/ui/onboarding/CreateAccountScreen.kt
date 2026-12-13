package app.waffle.android.ui.onboarding

import app.waffle.android.ui.theme.SippyTheme
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.components.OpenInNewIcon
import app.waffle.android.ui.theme.WaffleTheme

// The two sign-up pages the app can point at. They live here, in one object, so
// checking or changing them is one edit (design/sketches/welcome.html).
object ProviderSignUp {
    const val EUROSKY = "https://portal.eurosky.tech/create-account"
    const val BLUESKY = "https://bsky.app"
}

private data class Provider(
    val name: String,
    val note: String,
    val initial: String,
    val color: Color,
    val url: String,
)

private val providers = listOf(
    Provider("Eurosky", "Hosted in Europe", "E", Color(0xFF2F4FA2), ProviderSignUp.EUROSKY),
    Provider("Bluesky", "The largest provider", "B", Color(0xFF3B82D6), ProviderSignUp.BLUESKY),
)

// CreateAccountScreen sends people to a provider's own sign-up in the system
// browser, then back here to sign in; Waffle never creates the account itself.
@Composable
fun CreateAccountScreen(
    onOpenProvider: (String) -> Unit,
    onSignIn: () -> Unit,
    onBack: () -> Unit,
    onHowAccountsWork: () -> Unit,
) = SippyTheme {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .safeDrawingPadding(),
    ) {
        TextButton(onClick = onBack, modifier = Modifier.padding(start = 8.dp, top = 4.dp)) {
            Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = null)
            Spacer(Modifier.width(4.dp))
            Text("Back")
        }
        Column(
            modifier = Modifier
                .weight(1f)
                .verticalScroll(rememberScrollState())
                .padding(horizontal = 20.dp),
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text("Create an account", style = MaterialTheme.typography.headlineMedium)
            Text(
                "Pick where your account lives. It works in Sippy, Bluesky and other apps, " +
                    "and you can move it later.",
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(bottom = 6.dp),
            )
            providers.forEach { provider ->
                ProviderCard(provider, onClick = { onOpenProvider(provider.url) })
            }
            TextButton(onClick = onSignIn, modifier = Modifier.padding(top = 4.dp)) {
                Text("Already have one somewhere else? Sign in")
            }
        }
        TextButton(onClick = onHowAccountsWork, modifier = Modifier.fillMaxWidth()) {
            Text("How accounts work")
        }
    }
}

@Composable
private fun ProviderCard(provider: Provider, onClick: () -> Unit) {
    Surface(
        onClick = onClick,
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Row(
            modifier = Modifier.padding(14.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Box(
                modifier = Modifier
                    .size(40.dp)
                    .clip(RoundedCornerShape(11.dp))
                    .background(provider.color),
                contentAlignment = Alignment.Center,
            ) {
                Text(provider.initial, color = Color.White, fontWeight = FontWeight.Bold)
            }
            Column(Modifier.weight(1f)) {
                Text(provider.name, style = MaterialTheme.typography.titleMedium)
                Text(
                    provider.note,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Icon(
                OpenInNewIcon,
                contentDescription = null,
                tint = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
    }
}

@Preview
@Composable
private fun CreateAccountScreenPreview() {
    WaffleTheme {
        CreateAccountScreen(onOpenProvider = {}, onSignIn = {}, onBack = {}, onHowAccountsWork = {})
    }
}
