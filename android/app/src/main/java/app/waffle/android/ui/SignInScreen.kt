package app.waffle.android.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Button
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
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

// SignInScreen asks only for the account identity: the core resolves a handle,
// a DID or a PDS host from it (spec §4 step 1). Status is inline text, never a
// dialog, and the password is only ever typed in the browser.
@Composable
fun SignInScreen(
    coreVersion: String,
    busy: Boolean,
    notice: String?,
    onSignIn: (String) -> Unit,
) {
    var input by rememberSaveable { mutableStateOf("") }

    Column(
        modifier = Modifier
            .fillMaxSize()
            .safeDrawingPadding()
            .padding(horizontal = 24.dp, vertical = 32.dp),
        verticalArrangement = Arrangement.spacedBy(16.dp),
    ) {
        Text(
            "Wednesday Waffle · core $coreVersion",
            style = MaterialTheme.typography.titleMedium,
        )
        Text(
            "Sign in with your AT Protocol account.",
            style = MaterialTheme.typography.bodyLarge,
        )
        OutlinedTextField(
            value = input,
            onValueChange = { input = it },
            label = { Text("Handle, DID or PDS host") },
            placeholder = { Text("you.bsky.social") },
            singleLine = true,
            enabled = !busy,
            keyboardOptions = KeyboardOptions(
                keyboardType = KeyboardType.Text,
                imeAction = ImeAction.Go,
            ),
            keyboardActions = KeyboardActions(onGo = { onSignIn(input) }),
            modifier = Modifier.fillMaxWidth(),
        )
        Button(
            onClick = { onSignIn(input) },
            enabled = !busy && input.isNotBlank(),
            modifier = Modifier.fillMaxWidth(),
        ) {
            Text("Sign in")
        }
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
        Text(
            "Your password is typed on your own PDS in the browser; Waffle never " +
                "sees it and keeps only a token tied to this device.",
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }
}

@Preview
@Composable
private fun SignInScreenPreview() {
    MaterialTheme { SignInScreen("preview", busy = false, notice = null, onSignIn = {}) }
}
