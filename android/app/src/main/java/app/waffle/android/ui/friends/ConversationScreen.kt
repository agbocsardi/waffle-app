package app.waffle.android.ui.friends

import android.content.Context
import android.content.Intent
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
import androidx.compose.material.icons.filled.Share
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.PathEffect
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.waffle.android.data.Conversation
import app.waffle.android.data.Round
import app.waffle.android.data.Waffle
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.formatDate
import app.waffle.android.data.localTimeInPlace
import app.waffle.android.data.participants
import app.waffle.android.data.scheduleText
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.AvatarStack
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.theme.Rec
import app.waffle.android.ui.today.PendingUploadCard
import java.time.Instant
import java.time.ZoneId

// One conversation, newest round first: theirs and mine side by side for a
// direct, everyone's waffles in a row for a group. Rewatch only, except that a
// missing waffle on a due day is a tap away from recording it
// (design/sketches/archive-and-android.html).
//
// The share action sends the conversation space URI through the system share
// sheet: invitations are out-of-band, and the recipient pastes it into Accept
// invitation (spec/core-api.md).
private fun shareInvitation(context: Context, conversationID: String) {
    val share = Intent(Intent.ACTION_SEND).apply {
        type = "text/plain"
        putExtra(Intent.EXTRA_TEXT, conversationID)
    }
    context.startActivity(Intent.createChooser(share, "Share invitation"))
}

@Composable
fun ConversationScreen(
    store: WaffleStore,
    conversationID: String,
    onBack: () -> Unit,
    onPlay: (List<String>) -> Unit,
    onRecord: (Conversation) -> Unit,
) {
    // The store reads every conversation's rounds after each read of the
    // lists, so this is usually there on the first frame and follows sends and
    // watches. Only a conversation the lists have not reached yet is read here.
    val detail = store.detailNow(conversationID)
    LaunchedEffect(conversationID) {
        if (store.detailNow(conversationID) == null) store.loadDetail(conversationID)
    }
    // The header is drawn from the conversation the list already showed,
    // so the page arrives whole; only the rounds wait for the read.
    val conversation = detail?.conversation ?: store.conversation(conversationID)
    val context = LocalContext.current
    Column(Modifier.fillMaxSize()) {
        TopAppBar(
            title = {},
            navigationIcon = {
                IconButton(onClick = onBack) {
                    Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Friends")
                }
            },
            actions = {
                if (conversation != null) {
                    IconButton(onClick = { shareInvitation(context, conversation.id) }) {
                        Icon(Icons.Filled.Share, contentDescription = "Share invitation")
                    }
                }
            },
        )
        if (conversation == null) return@Column
        val rounds = detail?.rounds.orEmpty()
        val convUploads = store.pendingUploads.filter { it.conversationId == conversation.id }
        LazyColumn(
            // The last round has to clear the gesture bar, so its padding is
            // part of the content, not the viewport.
            contentPadding = PaddingValues(
                bottom = 32.dp + WindowInsets.navigationBars.asPaddingValues().calculateBottomPadding(),
            ),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            item { Header(store, conversation) }
            items(convUploads, key = { it.id }) { upload ->
                PendingUploadCard(
                    title = "Sending to ${conversation.title}",
                    upload = upload,
                    onRetryFailed = { store.retryUpload(upload.id) },
                    onNudgeRetry = { store.nudgePendingUploads() },
                    onCancel = { store.cancelUpload(upload.id) },
                )
            }
            items(rounds, key = { it.startMs }) { round ->
                RoundSection(
                    store = store,
                    conversation = conversation,
                    round = round,
                    showYourTurn = round.myTurnPending,
                    onPlay = onPlay,
                    onRecord = { onRecord(conversation) },
                )
            }
        }
    }
}

@Composable
private fun Header(store: WaffleStore, conversation: Conversation) {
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
            conversation.members.firstOrNull()?.let { localTimeInPlace(it, store.zone) }
        } else {
            null
        }
        val detail = listOfNotNull(scheduleText(conversation), localTime).joinToString(" · ")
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
    store: WaffleStore,
    conversation: Conversation,
    round: Round,
    showYourTurn: Boolean,
    onPlay: (List<String>) -> Unit,
    onRecord: () -> Unit,
) {
    Column(Modifier.padding(top = 10.dp)) {
        Text(
            roundLabel(round, store.zone),
            style = MaterialTheme.typography.labelLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            modifier = Modifier.padding(start = 20.dp, bottom = 8.dp),
        )
        if (conversation.kind == Conversation.Kind.Direct) {
            val peer = conversation.members.first()
            val theirs = round.waffles.firstOrNull { it.author.id == peer.id }
            val mine = round.waffles.firstOrNull { it.author.id == store.viewerDID }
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
                items(participants(conversation, store.me), key = { it.id }) { person ->
                    val waffle = round.waffles.firstOrNull { it.author.id == person.id }
                    if (waffle != null) {
                        WaffleTile(
                            waffle = waffle,
                            label = if (person.id == store.viewerDID) "You" else person.name,
                            modifier = Modifier.size(width = 100.dp, height = 150.dp),
                            onPlay = onPlay,
                        )
                    } else if (person.id == store.viewerDID && showYourTurn) {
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
        VideoThumbnail(waffle.localPath, Modifier.fillMaxSize(), corner = 18.dp)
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

/// "This week" for the current round, else the date it started in my zone.
private fun roundLabel(round: Round, zone: ZoneId): String =
    if (round.current) "This week" else formatDate(Instant.ofEpochMilli(round.startMs).atZone(zone).toLocalDate())
