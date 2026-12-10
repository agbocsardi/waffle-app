package app.waffle.android.ui.friends

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.SheetValue
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.components.WafflePrimaryButton

// Invites are out of scope for round 1a, so the sheet is honest about it: the
// field takes a handle and the button says the rest is coming. The core will
// own the invite record, so nothing here pretends to send one
// (design/ui-build.md).
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun InviteSheet(onDismiss: () -> Unit) {
    var handle by rememberSaveable { mutableStateOf("") }
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        // These sheets are short enough to open at full height: no half state to
        // drag out of before the button is reachable.
        sheetState = rememberBottomSheetState(
            initialValue = SheetValue.Hidden,
            enabledValues = setOf(SheetValue.Hidden, SheetValue.Expanded),
        ),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 24.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Text("Invite by handle", style = MaterialTheme.typography.headlineSmall)
            Text(
                "Waffle finds people by their handle, never by an internal ID.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedTextField(
                value = handle,
                onValueChange = { handle = it },
                singleLine = true,
                placeholder = { Text("friend.bsky.social") },
                leadingIcon = { Text("@") },
                modifier = Modifier.fillMaxWidth(),
            )
            WafflePrimaryButton(onClick = {}, enabled = false, modifier = Modifier.fillMaxWidth()) {
                Text("Coming soon")
            }
        }
    }
}
