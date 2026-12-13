package app.waffle.android.ui.onboarding

import androidx.compose.foundation.Image
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import app.waffle.android.R
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import app.waffle.android.ui.theme.SippyTheme
import app.waffle.android.ui.theme.WaffleTheme

@Composable
fun WelcomeScreen(
    onSignIn: () -> Unit,
    onCreateAccount: () -> Unit,
    onHowAccountsWork: () -> Unit,
) = SippyTheme {
    Column(
        modifier = Modifier.fillMaxSize().safeDrawingPadding()
            .verticalScroll(rememberScrollState()).padding(horizontal = 24.dp, vertical = 32.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Image(painterResource(R.drawable.sippy_mug), null, Modifier.size(132.dp, 152.dp))
        Spacer(Modifier.height(14.dp))
        Image(
            painterResource(R.drawable.sippy_wordmark),
            contentDescription = "Sippy",
            modifier = Modifier.size(148.dp, 62.dp),
            colorFilter = ColorFilter.tint(MaterialTheme.colorScheme.primary),
        )
        Spacer(Modifier.height(12.dp))
        Text(
            "A short video for each friend, once a week.",
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.widthIn(max = 260.dp),
        )
        Spacer(Modifier.height(36.dp))
        WafflePrimaryButton(onClick = onSignIn, useAccent = true, modifier = Modifier.widthIn(max = 360.dp).fillMaxWidth()) {
            Text("Sign in")
        }
        Spacer(Modifier.height(10.dp))
        WaffleSecondaryButton(onClick = onCreateAccount, modifier = Modifier.widthIn(max = 360.dp).fillMaxWidth()) {
            Text("Create an account")
        }
        TextButton(onClick = onHowAccountsWork) {
            Text("How accounts work")
        }
    }
}

@Preview
@Composable
private fun WelcomeScreenPreview() {
    WaffleTheme { WelcomeScreen(onSignIn = {}, onCreateAccount = {}, onHowAccountsWork = {}) }
}
