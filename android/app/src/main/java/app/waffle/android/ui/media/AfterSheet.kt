package app.waffle.android.ui.media

import android.content.Intent
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowForward
import androidx.compose.material.icons.filled.Share
import androidx.compose.material3.AssistChip
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.SheetValue
import androidx.compose.material3.Text
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import app.waffle.android.data.Conversation
import app.waffle.android.data.WaffleStore
import app.waffle.android.ui.components.CopyIcon
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleRecordButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch

// After the last waffle (or on closing with notes to lose), the sheet is what
// the run of waffles leaves behind: the notes, ways to get them out, and the two
// things worth doing next. Nothing here starts playing by itself
// (design/sketches/main-loop.html, phone 3).
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AfterSheet(
    store: WaffleStore,
    conversation: Conversation,
    notes: List<Note>,
    onDismiss: () -> Unit,
    onRecord: () -> Unit,
    onPlayConversation: (Conversation) -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    var copied by remember { mutableStateOf(false) }
    val sheetState = rememberBottomSheetState(initialValue = SheetValue.Hidden)

    // A group mixes senders, so the sheet names them; a direct conversation has
    // only one and the name would just repeat the title.
    val severalSenders = notes.map { it.sender }.distinct().size > 1
    val copyText = notes.joinToString("\n") { "${it.stamp} ${it.text}" }
    val title = if (conversation.kind == Conversation.Kind.Direct) {
        "Your notes for ${conversation.title}"
    } else {
        "Your notes"
    }
    // Both lines are Today's state, which the core filled: it is my turn where
    // Your turn names this conversation, and the next thing to watch is the
    // first New waffle.
    val myTurn = store.today?.yourTurn?.any { it.conversation.id == conversation.id } == true
    val next = store.today?.new?.firstOrNull()?.let { waffle ->
        store.conversation(waffle.conversationId)?.let { it to waffle }
    }

    // No notes and nothing to do next: there is nothing to say, so the sheet
    // does not sit there empty.
    if (notes.isEmpty() && !myTurn && next == null) {
        LaunchedEffect(Unit) { onDismiss() }
        return
    }

    ModalBottomSheet(
        onDismissRequest = onDismiss,
        sheetState = sheetState,
        // Material 3.5's drag handle draws a filled plate behind it, which reads
        // as a grey box on the paper sheet. The sheet is short enough that the
        // handle is not needed (design/ui-build.md, "Polish (round 1c)").
        dragHandle = null,
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(start = 20.dp, end = 20.dp, top = 16.dp, bottom = 20.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            // No notes is a normal end to a run: the section simply is not there.
            if (notes.isNotEmpty()) {
                Text(title, style = MaterialTheme.typography.titleMedium)
                Column(
                    modifier = Modifier
                        .fillMaxWidth()
                        .background(
                            MaterialTheme.colorScheme.surfaceContainerHigh,
                            RoundedCornerShape(16.dp),
                        )
                        .padding(14.dp),
                    verticalArrangement = Arrangement.spacedBy(6.dp),
                ) {
                    notes.forEach { note ->
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            Text(
                                note.stamp,
                                style = MaterialTheme.typography.labelMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                            Text(
                                if (severalSenders) "${note.sender} · ${note.text}" else note.text,
                                style = MaterialTheme.typography.bodyMedium,
                                modifier = Modifier.padding(start = 8.dp),
                            )
                        }
                    }
                }
                Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                    WafflePrimaryButton(
                        onClick = {
                            copyToClipboard(context, copyText)
                            copied = true
                            scope.launch {
                                delay(1500L)
                                copied = false
                            }
                        },
                        modifier = Modifier.weight(1f),
                    ) {
                        // The button keeps its own confirmation: a snackbar would
                        // cover the sheet and Android 13+ already shows one.
                        if (copied) {
                            Text("Copied")
                        } else {
                            Icon(CopyIcon, contentDescription = null, modifier = Modifier.size(17.dp))
                            Spacer(Modifier.width(8.dp))
                            Text("Copy")
                        }
                    }
                    WaffleSecondaryButton(
                        onClick = {
                            val share = Intent(Intent.ACTION_SEND).apply {
                                type = "text/plain"
                                putExtra(Intent.EXTRA_TEXT, copyText)
                            }
                            context.startActivity(Intent.createChooser(share, "Share notes"))
                        },
                        modifier = Modifier.weight(1f),
                    ) {
                        Icon(Icons.Filled.Share, contentDescription = null, modifier = Modifier.size(18.dp))
                        Spacer(Modifier.width(8.dp))
                        Text("Share")
                    }
                }
            }
            if (myTurn) {
                WaffleRecordButton(onClick = onRecord, modifier = Modifier.fillMaxWidth()) {
                    Box(
                        Modifier
                            .size(9.dp)
                            .background(Color.White, CircleShape),
                    )
                    Text(
                        "Record yours for ${conversation.title}",
                        modifier = Modifier.padding(start = 8.dp),
                    )
                }
            }
            if (next != null) {
                val (nextConversation, nextWaffle) = next
                AssistChip(
                    onClick = { onPlayConversation(nextConversation) },
                    // "Leo, Climbing crew", but a direct conversation is already
                    // named after the person, so it is not said twice.
                    label = { Text("Next · ${nextLabel(nextWaffle.author.name, nextConversation)}") },
                    leadingIcon = {
                        Icon(
                            Icons.AutoMirrored.Filled.ArrowForward,
                            contentDescription = null,
                            modifier = Modifier.size(16.dp),
                        )
                    },
                )
            }
        }
    }
}

private fun nextLabel(sender: String, conversation: Conversation): String =
    if (sender == conversation.title) sender else "$sender, ${conversation.title}"
