package app.waffle.android.ui.friends

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.asPaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.waffle.android.sample.Conversation
import app.waffle.android.sample.Round
import app.waffle.android.sample.SampleStore
import app.waffle.android.sample.Waffle
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.AvatarStack
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.theme.Rec

// One conversation, newest round first: theirs and mine side by side for a
// direct, everyone's waffles in a row for a group. Rewatch only, except that a
// missing waffle on a due day is a tap away from recording it
// (design/sketches/archive-and-android.html).
@Composable
fun ConversationScreen(
    store: SampleStore,
    conversation: Conversation,
    onBack: () -> Unit,
    onPlay: (List<String>) -> Unit,
    onRecord: (Conversation) -> Unit,
) {
    val rounds = store.rounds(conversation)
    val yourTurn = store.yourTurn.any { it.id == conversation.id }
    Column(Modifier.fillMaxSize()) {
        TopAppBar(
            title = {},
            navigationIcon = {
                IconButton(onClick = onBack) {
                    Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Friends")
                }
            },
        )
        LazyColumn(
            // The last round has to clear the gesture bar, so its padding is
            // part of the content, not the viewport.
            contentPadding = PaddingValues(
                bottom = 32.dp + WindowInsets.navigationBars.asPaddingValues().calculateBottomPadding(),
            ),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            item { Header(store, conversation) }
            items(rounds, key = { it.day.toString() }) { round ->
                RoundSection(
                    store = store,
                    conversation = conversation,
                    round = round,
                    showYourTurn = yourTurn && round == rounds.first(),
                    onPlay = onPlay,
                    onRecord = { onRecord(conversation) },
                )
            }
        }
    }
}

@Composable
private fun Header(store: SampleStore, conversation: Conversation) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 20.dp, vertical = 8.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        if (conversation.members.size == 1) {
            val peer = conversation.members.first()
            Avatar(peer.name, peer.photoPath, 52.dp)
        } else {
            AvatarStack(conversation.members, 52.dp)
        }
        Text(
            conversation.title,
            style = MaterialTheme.typography.titleMedium,
            modifier = Modifier.padding(top = 8.dp),
        )
        val localTime = if (conversation.kind == Conversation.Kind.Direct) {
            conversation.members.firstOrNull()?.let { store.localTimeInPlace(it) }
        } else {
            null
        }
        val detail = listOfNotNull(store.scheduleText(conversation), localTime).joinToString(" · ")
        Text(
            detail,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
    }
}

@Composable
private fun RoundSection(
    store: SampleStore,
    conversation: Conversation,
    round: Round,
    showYourTurn: Boolean,
    onPlay: (List<String>) -> Unit,
    onRecord: () -> Unit,
) {
    Column(Modifier.padding(top = 10.dp)) {
        Text(
            round.label,
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(start = 20.dp, bottom = 8.dp),
        )
        if (conversation.kind == Conversation.Kind.Direct) {
            val peer = conversation.members.first()
            val theirs = round.waffles.firstOrNull { it.author.id == peer.id }
            val mine = round.waffles.firstOrNull { it.author.id == SampleStore.ME_ID }
            Row(
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(horizontal = 20.dp),
                horizontalArrangement = Arrangement.spacedBy(10.dp),
            ) {
                TheirTile(
                    waffle = theirs,
                    label = peer.name,
                    modifier = Modifier.weight(1f),
                    onPlay = onPlay,
                )
                if (mine != null) {
                    WaffleTile(
                        waffle = mine,
                        label = "You",
                        modifier = Modifier.weight(1f),
                        onPlay = onPlay,
                    )
                } else if (showYourTurn) {
                    YourTurnTile(Modifier.weight(1f), onRecord)
                }
            }
        } else {
            LazyRow(
                contentPadding = PaddingValues(horizontal = 20.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                items(store.participants(conversation), key = { it.id }) { person ->
                    val waffle = round.waffles.firstOrNull { it.author.id == person.id }
                    if (waffle != null) {
                        WaffleTile(
                            waffle = waffle,
                            label = if (person.id == SampleStore.ME_ID) "You" else person.name,
                            modifier = Modifier.size(width = 100.dp, height = 150.dp),
                            onPlay = onPlay,
                        )
                    } else if (person.id == SampleStore.ME_ID && showYourTurn) {
                        YourTurnTile(Modifier.size(width = 100.dp, height = 150.dp), onRecord)
                    }
                }
            }
        }
    }
}

// A round with no waffle from the peer still needs a tile so the pair keeps its
// shape; it is just empty until they send.
@Composable
private fun TheirTile(
    waffle: Waffle?,
    label: String,
    modifier: Modifier,
    onPlay: (List<String>) -> Unit,
) {
    if (waffle != null) {
        WaffleTile(waffle, label, modifier, onPlay)
    } else {
        Box(modifier.height(150.dp))
    }
}

@Composable
private fun WaffleTile(
    waffle: Waffle,
    label: String,
    modifier: Modifier,
    onPlay: (List<String>) -> Unit,
) {
    Box(
        modifier = modifier
            .height(150.dp)
            .clickable { onPlay(listOf(waffle.id)) },
    ) {
        VideoThumbnail(waffle.source, Modifier.fillMaxSize(), corner = 18.dp)
        Text(
            label,
            color = Color.White,
            style = MaterialTheme.typography.labelMedium,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier
                .align(Alignment.BottomStart)
                .padding(10.dp)
                .background(Color.Black.copy(alpha = 0.35f), RoundedCornerShape(10.dp))
                .padding(horizontal = 8.dp, vertical = 3.dp),
        )
    }
}

@Composable
private fun YourTurnTile(modifier: Modifier, onRecord: () -> Unit) {
    val outline = MaterialTheme.colorScheme.outlineVariant
    Box(
        modifier = modifier
            .height(150.dp)
            .drawBehind {
                val dash = PathEffect.dashPathEffect(
                    floatArrayOf(7.dp.toPx(), 5.dp.toPx()),
                )
                drawRoundRect(
                    color = outline,
                    cornerRadius = CornerRadius(18.dp.toPx()),
                    style = Stroke(width = 1.5.dp.toPx(), pathEffect = dash),
                )
            }
            .clickable(onClick = onRecord),
        contentAlignment = Alignment.Center,
    ) {
        Column(horizontalAlignment = Alignment.CenterHorizontally) {
            Box(
                Modifier
                    .size(12.dp)
                    .background(Rec, CircleShape),
            )
            Text(
                "Your turn",
                style = MaterialTheme.typography.labelMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(top = 8.dp),
            )
        }
    }
}
