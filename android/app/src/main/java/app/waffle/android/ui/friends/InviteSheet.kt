package app.waffle.android.ui.friends

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.SheetValue
import androidx.compose.material3.Text
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import app.waffle.android.data.InviteResult
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import kotlinx.coroutines.launch

private enum class InviteAction { Start, Accept }

// Invite by handle starts (or reopens) the single 1:1 conversation with that
// account; Accept joins a conversation whose space link a friend shared
// out-of-band (spec/core-api.md). Errors stay inline, never in a dialog.
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun InviteSheet(
    onDismiss: () -> Unit,
    onStartDirect: suspend (String) -> InviteResult,
    onAcceptInvitation: suspend (String) -> InviteResult,
    onOpenConversation: (String) -> Unit,
) {
    var handle by rememberSaveable { mutableStateOf("") }
    var inviteLink by rememberSaveable { mutableStateOf("") }
    var startError by rememberSaveable { mutableStateOf<String?>(null) }
    var acceptError by rememberSaveable { mutableStateOf<String?>(null) }
    var busyAction by remember { mutableStateOf<InviteAction?>(null) }
    val scope = rememberCoroutineScope()
    val busy = busyAction != null

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        // These sheets are short enough to open at full height: no half state to
        // drag out of before the buttons are reachable.
        sheetState = rememberBottomSheetState(
            initialValue = SheetValue.Hidden,
            enabledValues = setOf(SheetValue.Hidden, SheetValue.Expanded),
        ),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .verticalScroll(rememberScrollState())
                .imePadding()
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
                onValueChange = {
                    handle = it
                    startError = null
                },
                singleLine = true,
                enabled = !busy,
                placeholder = { Text("friend.bsky.social") },
                leadingIcon = { Text("@") },
                modifier = Modifier.fillMaxWidth(),
            )
            InlineError(startError)
            WafflePrimaryButton(
                onClick = {
                    scope.launch {
                        busyAction = InviteAction.Start
                        startError = null
                        when (val result = onStartDirect(handle)) {
                            is InviteResult.Opened -> {
                                busyAction = null
                                onOpenConversation(result.conversationId)
                            }
                            is InviteResult.Failed -> {
                                busyAction = null
                                startError = result.message
                            }
                        }
                    }
                },
                enabled = !busy && handle.isNotBlank(),
                useAccent = true,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(if (busyAction == InviteAction.Start) "Starting…" else "Start conversation")
            }

            Text(
                "Accept an invitation",
                style = MaterialTheme.typography.titleMedium,
                modifier = Modifier.padding(top = 8.dp),
            )
            Text(
                "Paste the conversation link a friend shared with you.",
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            OutlinedTextField(
                value = inviteLink,
                onValueChange = {
                    inviteLink = it
                    acceptError = null
                },
                singleLine = true,
                enabled = !busy,
                placeholder = { Text("at://…/space/app.sippy.temp.conversation/…") },
                modifier = Modifier.fillMaxWidth(),
            )
            InlineError(acceptError)
            WaffleSecondaryButton(
                onClick = {
                    scope.launch {
                        busyAction = InviteAction.Accept
                        acceptError = null
                        when (val result = onAcceptInvitation(inviteLink)) {
                            is InviteResult.Opened -> {
                                busyAction = null
                                onOpenConversation(result.conversationId)
                            }
                            is InviteResult.Failed -> {
                                busyAction = null
                                acceptError = result.message
                            }
                        }
                    }
                },
                enabled = !busy && inviteLink.isNotBlank(),
                modifier = Modifier.fillMaxWidth(),
            ) {
                Text(if (busyAction == InviteAction.Accept) "Accepting…" else "Accept invitation")
            }
        }
    }
}

@Composable
private fun InlineError(message: String?) {
    message ?: return
    Text(
        message,
        style = MaterialTheme.typography.bodyMedium,
        color = MaterialTheme.colorScheme.error,
    )
}
