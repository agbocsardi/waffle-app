package app.waffle.android.ui.media

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.unit.dp
import app.waffle.android.sample.Conversation
import app.waffle.android.sample.SampleStore

// Round 1b placeholder for Record: the camera arrives next, so this is a black
// screen with a close button and a pretend send, enough to walk the loop
// (new waffle -> watched -> your turn -> sent -> quiet day) end to end.
// Delete this file when the real RecordScreen arrives.

@Composable
fun RecordScreen(
    conversation: Conversation,
    store: SampleStore,
    onClose: () -> Unit,
) {
    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        IconButton(
            onClick = onClose,
            modifier = Modifier
                .align(Alignment.TopEnd)
                .safeDrawingPadding()
                .padding(8.dp),
        ) {
            Icon(Icons.Filled.Close, contentDescription = "Close", tint = Color.White)
        }
        Column(
            modifier = Modifier
                .align(Alignment.Center)
                .padding(horizontal = 24.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(10.dp),
        ) {
            Text("Record", color = Color.White, style = MaterialTheme.typography.titleLarge)
            Text(
                conversation.title,
                color = Color.White.copy(alpha = 0.7f),
                style = MaterialTheme.typography.bodyMedium,
            )
            Text(
                "The camera arrives in round 1b.",
                color = Color.White.copy(alpha = 0.5f),
                style = MaterialTheme.typography.bodySmall,
            )
            Button(
                onClick = {
                    store.addMyWaffle(conversation.id, SampleStore.MY_CLIP)
                    onClose()
                },
                modifier = Modifier.padding(top = 8.dp),
            ) {
                Text("Pretend send")
            }
        }
    }
}
