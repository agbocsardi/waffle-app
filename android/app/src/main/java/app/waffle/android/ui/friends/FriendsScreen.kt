package app.waffle.android.ui.friends

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material3.TextButton
import androidx.compose.material3.FilledTonalIconButton
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.waffle.android.data.LoadState
import app.waffle.android.data.Conversation
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.friendSubtitle
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.AvatarStack
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.components.prefetchVideoFrames

// Friends is the archive: one row per conversation, newest waffle on the right.
// The doing happens on Today; this is for rewatch and for starting a new one
// (design/sketches/archive-and-android.html).
@Composable
fun FriendsScreen(
    store: WaffleStore,
    onOpenConversation: (Conversation) -> Unit,
    onInvite: () -> Unit,
) {
    Column(Modifier.fillMaxSize()) {
        Row(
            modifier = Modifier
                .fillMaxWidth()
                .padding(start = 20.dp, end = 16.dp, top = 10.dp, bottom = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
        ) {
            Text(
                "Friends",
                style = MaterialTheme.typography.headlineMedium,
                modifier = Modifier.weight(1f),
            )
            FilledTonalIconButton(onClick = onInvite) {
                Icon(Icons.Filled.Add, contentDescription = "Invite someone")
            }
        }
        LazyColumn(
            contentPadding = PaddingValues(start = 20.dp, end = 20.dp, top = 6.dp, bottom = 28.dp),
        ) {
            if (store.conversations.isEmpty()) {
                item {
                    Column(Modifier.fillMaxWidth().padding(vertical = 32.dp),
                        horizontalAlignment = Alignment.CenterHorizontally,
                        verticalArrangement = Arrangement.spacedBy(8.dp),
                    ) {
                        when (store.loadState) {
                            LoadState.Loading -> Text("Loading friends…")
                            LoadState.Failed -> {
                                Text("Couldn’t load your conversations.")
                                TextButton(onClick = { store.retry() }) { Text("Try again") }
                            }
                            LoadState.Loaded -> {
                                Text("No conversations yet", style = MaterialTheme.typography.titleMedium)
                                Text("Your weekly check-ins with friends will appear here.",
                                    color = MaterialTheme.colorScheme.onSurfaceVariant)
                            }
                        }
                    }
                }
            }
            items(store.conversations, key = { it.id }) { conversation ->
                // A row on screen is a conversation that may be opened next:
                // the stills of its newest rounds load now, so it opens with
                // pictures rather than placeholders.
                val detail = store.detailNow(conversation.id)
                val context = LocalContext.current
                LaunchedEffect(detail) {
                    detail ?: return@LaunchedEffect
                    prefetchVideoFrames(
                        context,
                        detail.rounds.take(PREFETCH_ROUNDS).flatMap { round -> round.waffles.map { it.localPath } },
                    )
                }
                FriendRow(conversation, onClick = { onOpenConversation(conversation) })
            }
        }
    }
}

@Composable
private fun FriendRow(conversation: Conversation, onClick: () -> Unit) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(onClick = onClick)
            .padding(vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        if (conversation.members.size == 1) {
            val peer = conversation.members.first()
            Avatar(peer.name, peer.photoPath, 40.dp)
        } else {
            AvatarStack(conversation.members, 40.dp)
        }
        Column(Modifier.weight(1f)) {
            Text(
                conversation.title,
                style = MaterialTheme.typography.titleSmall,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                friendSubtitle(conversation),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
        conversation.latest?.let { waffle ->
            VideoThumbnail(
                waffle.localPath,
                Modifier
                    .width(34.dp)
                    .height(46.dp),
                corner = 9.dp,
            )
        }
    }
}

private const val PREFETCH_ROUNDS = 3
