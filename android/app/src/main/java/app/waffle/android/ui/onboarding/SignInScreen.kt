package app.waffle.android.ui.onboarding

import app.waffle.android.ui.theme.SippyTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Icon
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.theme.WaffleTheme

// SignInScreen asks only for the account identity: the core resolves a handle, a
// DID or a PDS host from it (spec §4 step 1). Busy and errors are inline text,
// never a dialog, and the password is only ever typed in the browser
// (design/sketches/welcome.html).
@Composable
fun SignInScreen(
    busy: Boolean,
    notice: String?,
    onSignIn: (String) -> Unit,
    onBack: () -> Unit,
    onHowAccountsWork: () -> Unit,
) = SippyTheme {
    var input by rememberSaveable { mutableStateOf("") }
    val handle = input.trim()

    Column(
        modifier = Modifier
            .fillMaxSize()
            .safeDrawingPadding()
            .imePadding(),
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
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text("Sign in", style = MaterialTheme.typography.headlineMedium)
            Text(
                "Use your Bluesky handle, or any other AT Protocol account.",
                style = MaterialTheme.typography.bodyLarge,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedTextField(
                value = input,
                onValueChange = { input = it },
                leadingIcon = { Text("@") },
                placeholder = { Text("robin.bsky.social") },
                singleLine = true,
                enabled = !busy,
                keyboardOptions = KeyboardOptions(
                    keyboardType = KeyboardType.Text,
                    imeAction = ImeAction.Go,
                ),
                keyboardActions = KeyboardActions(onGo = { if (handle.isNotEmpty()) onSignIn(handle) }),
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = 10.dp),
            )
            Text(
                "Your provider's page opens next. Sippy never sees your password.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            if (busy) {
                LinearProgressIndicator(Modifier.fillMaxWidth())
            }
            notice?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.error,
                )
            }
        }
        Column(Modifier.padding(horizontal = 20.dp, vertical = 12.dp)) {
            WafflePrimaryButton(
                onClick = { onSignIn(handle) },
                useAccent = true,
                enabled = !busy && handle.isNotEmpty(),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text("Continue")
            }
            TextButton(onClick = onHowAccountsWork, modifier = Modifier.fillMaxWidth()) {
                Text("How accounts work")
            }
        }
        Spacer(Modifier.height(4.dp))
    }
}

@Preview
@Composable
private fun SignInScreenPreview() {
    WaffleTheme {
        SignInScreen(busy = false, notice = null, onSignIn = {}, onBack = {}, onHowAccountsWork = {})
    }
}
