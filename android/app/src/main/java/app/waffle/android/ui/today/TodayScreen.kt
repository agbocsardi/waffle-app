package app.waffle.android.ui.today

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyRow
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.itemsIndexed
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Button
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.carousel.HorizontalMultiBrowseCarousel
import androidx.compose.material3.carousel.rememberCarouselState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.rotate
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ColorFilter
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import app.waffle.android.R
import app.waffle.android.data.Conversation
import app.waffle.android.data.LoadState
import app.waffle.android.data.PendingUpload
import app.waffle.android.data.TodayData
import app.waffle.android.data.Turn
import app.waffle.android.data.Waffle
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.formatDate
import app.waffle.android.data.formatDuration
import app.waffle.android.data.formatWeekday
import app.waffle.android.data.nextDueText
import app.waffle.android.data.turnSubtitle
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.AvatarStack
import app.waffle.android.ui.components.LoadingIndicator
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.theme.TodayHoney
import app.waffle.android.ui.theme.TodayOnHoney
import app.waffle.android.ui.theme.Rec
import java.time.LocalDate
import java.time.ZoneId
import kotlinx.coroutines.launch

// Today is the whole app on most days: what came in on top, who I owe a waffle
// below, and nothing else. A quiet day says when the next one is instead
// (design/sketches/main-loop.html, archive-and-android.html).
@Composable
fun TodayScreen(
    store: WaffleStore,
    onOpenSettings: () -> Unit,
    onPlay: (List<String>) -> Unit,
    onRecord: (Conversation) -> Unit,
    onOpenConversation: (Conversation) -> Unit,
) {
    val today = store.today
    if (store.loadState == LoadState.Failed) {
        // A failed open or seed will not end by waiting, so say so and offer the
        // one thing that can help, inline rather than on a dialog.
        LoadFailed(onRetry = { store.retry() })
        return
    }
    if (today == null) {
        // The core reads the cache off the main thread, so the first frame has
        // nothing yet; it is one local read, not a wait.
        LoadingIndicator()
        return
    }
    val scope = rememberCoroutineScope()
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = 28.dp),
    ) {
        item { Header(store, onOpenSettings) }
        if (store.syncing) {
            item {
                LinearProgressIndicator(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 20.dp, vertical = 4.dp),
                )
            }
        }
        store.syncError?.let { err ->
            item { SyncErrorBanner(message = err, onRetry = { store.syncNow() }) }
        }
        if (store.pendingUploads.isNotEmpty()) {
            item { SectionLabel("Sending", "${store.pendingUploads.size}") }
            items(store.pendingUploads, key = { it.id }) { upload ->
                PendingUploadCard(
                    title = store.conversation(upload.conversationId)?.title ?: "Video",
                    upload = upload,
                    onRetryFailed = { store.retryUpload(upload.id) },
                    onNudgeRetry = { store.nudgePendingUploads() },
                    onCancel = { store.cancelUpload(upload.id) },
                )
            }
        }
        if (today.quiet) {
            item { QuietDay(today, store.zone) }
            if (today.recent.isNotEmpty()) {
                item { SectionLabel("Last week", "Rewatch") }
                item { RecentRow(store, today.recent, onPlay) }
            }
        } else {
            if (today.new.isNotEmpty()) {
                item { SectionLabel("New", "${today.new.size} to watch", isNew = true) }
                item {
                    NewCarousel(
                        store = store,
                        new = today.new,
                        // A New tile opens its conversation's unseen waffles, which
                        // the core orders for playback.
                        onPlay = { conversationID ->
                            // Known from the last read in almost every case, so
                            // the tap plays at once; the core is asked otherwise.
                            val known = store.unseenNow(conversationID)
                            if (known != null) {
                                onPlay(known.map { it.id })
                            } else {
                                scope.launch {
                                    onPlay(store.unseen(conversationID).map { it.id })
                                }
                            }
                        },
                    )
                }
            }
            if (today.yourTurn.isNotEmpty()) {
                item { SectionLabel("Your turn", null) }
                itemsIndexed(today.yourTurn, key = { _, turn -> turn.conversation.id }) { index, turn ->
                    TurnRow(
                        store = store,
                        turn = turn,
                        shape = groupShape(index, today.yourTurn.size),
                        onRecord = { onRecord(turn.conversation) },
                        onOpen = { onOpenConversation(turn.conversation) },
                    )
                }
            }
        }
    }
}

@Composable
private fun SyncErrorBanner(message: String, onRetry: () -> Unit) {
    Surface(
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.errorContainer,
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 6.dp),
    ) {
        Row(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            Text(
                message,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onErrorContainer,
                modifier = Modifier.weight(1f),
            )
            TextButton(onClick = onRetry) { Text("Retry") }
        }
    }
}

@Composable
internal fun PendingUploadCard(
    title: String,
    upload: PendingUpload,
    onRetryFailed: () -> Unit,
    onNudgeRetry: () -> Unit,
    onCancel: () -> Unit,
) {
    Surface(
        shape = RoundedCornerShape(18.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 4.dp),
    ) {
        Column(
            modifier = Modifier.padding(horizontal = 14.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically) {
                Column(Modifier.weight(1f)) {
                    Text(
                        title,
                        style = MaterialTheme.typography.titleSmall,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    val detail = when {
                        upload.isFailed -> upload.lastError.ifBlank { "Upload failed" }
                        upload.lastError.isNotBlank() ->
                            "Retrying (${upload.completedSteps}/${upload.totalSteps}): ${upload.lastError}"
                        upload.totalSteps > 0L ->
                            "Uploading step ${upload.completedSteps} of ${upload.totalSteps}"
                        else -> "Queued for upload"
                    }
                    Text(
                        detail,
                        style = MaterialTheme.typography.bodySmall,
                        color = if (upload.isFailed) {
                            MaterialTheme.colorScheme.error
                        } else {
                            MaterialTheme.colorScheme.onSurfaceVariant
                        },
                    )
                }
                if (upload.isFailed) {
                    TextButton(onClick = onRetryFailed) { Text("Retry") }
                } else if (upload.lastError.isNotBlank()) {
                    TextButton(onClick = onNudgeRetry) { Text("Retry now") }
                }
                TextButton(onClick = onCancel) { Text("Cancel") }
            }
            if (!upload.isFailed && upload.totalSteps > 0L) {
                LinearProgressIndicator(
                    progress = { (upload.completedSteps.toFloat() / upload.totalSteps.toFloat()).coerceIn(0f, 1f) },
                    modifier = Modifier.fillMaxWidth(),
                )
            }
        }
    }
}

@Composable
private fun LoadFailed(onRetry: () -> Unit) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(horizontal = 30.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
        verticalArrangement = Arrangement.Center,
    ) {
        Text(
            "Couldn’t load your videos",
            style = MaterialTheme.typography.titleMedium,
            textAlign = TextAlign.Center,
        )
        Text(
            "Something went wrong reading them from this phone.",
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(top = 6.dp),
        )
        Button(
            onClick = onRetry,
            shape = RoundedCornerShape(20.dp),
            modifier = Modifier.padding(top = 18.dp),
        ) {
            Text("Retry")
        }
    }
}

@Composable
private fun Header(store: WaffleStore, onOpenSettings: () -> Unit) {
    val today = LocalDate.now(store.zone)
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 20.dp, end = 20.dp, top = 10.dp, bottom = 6.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        Image(
            painterResource(R.drawable.sippy_wordmark),
            contentDescription = "Sippy",
            modifier = Modifier.size(84.dp, 36.dp),
            colorFilter = ColorFilter.tint(MaterialTheme.colorScheme.primary),
        )
        Column(Modifier.weight(1f), horizontalAlignment = Alignment.End) {
            Text(
                formatDate(today),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Text(formatWeekday(today), style = MaterialTheme.typography.titleMedium)
        }
        Avatar(
            name = store.me.name,
            photoPath = store.me.photoPath,
            size = 48.dp,
            modifier = Modifier
                .clip(CircleShape)
                .clickable(onClick = onOpenSettings),
        )
    }
}

@Composable
private fun SectionLabel(title: String, detail: String?, isNew: Boolean = false) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 20.dp, end = 20.dp, top = 16.dp, bottom = 8.dp),
        verticalAlignment = Alignment.Bottom,
    ) {
        if (isNew) {
            Text(
                title,
                style = MaterialTheme.typography.labelLarge,
                color = TodayOnHoney,
                modifier = Modifier
                    .background(TodayHoney, CircleShape)
                    .padding(horizontal = 10.dp, vertical = 3.dp),
            )
        } else {
            Text(title, style = MaterialTheme.typography.titleMedium)
        }
        if (detail != null) {
            Text(
                detail,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(start = 10.dp, bottom = 2.dp),
            )
        }
    }
}

@Composable
private fun NewCarousel(
    store: WaffleStore,
    new: List<Waffle>,
    onPlay: (String) -> Unit,
) {
    val state = rememberCarouselState { new.size }
    HorizontalMultiBrowseCarousel(
        state = state,
        preferredItemWidth = 150.dp,
        modifier = Modifier
            .fillMaxWidth()
            .height(200.dp),
        itemSpacing = 8.dp,
        contentPadding = PaddingValues(horizontal = 16.dp),
    ) { index ->
        val waffle = new[index]
        NewTile(
            waffle = waffle,
            // A direct conversation is already named after the sender, so the
            // second line would just say the name twice. Only a group adds
            // something ("Anna / Climbing crew").
            groupName = store.conversation(waffle.conversationId)
                ?.takeIf { it.kind == Conversation.Kind.Group }
                ?.title,
            onClick = { onPlay(waffle.conversationId) },
        )
    }
}

@Composable
private fun NewTile(waffle: Waffle, groupName: String?, onClick: () -> Unit) {
    val shape = RoundedCornerShape(26.dp)
    Box(
        modifier = Modifier
            .fillMaxSize()
            .clip(shape)
            .clickable(onClick = onClick),
    ) {
        VideoThumbnail(waffle.localPath, Modifier.fillMaxSize(), corner = 26.dp)
        // The shade keeps the name readable whatever frame the clip opens on.
        Box(
            Modifier
                .fillMaxSize()
                .background(
                    Brush.verticalGradient(
                        listOf(Color.Transparent, Color.Transparent, Color.Black.copy(alpha = 0.45f)),
                    ),
                ),
        )
        Box(
            Modifier
                .align(Alignment.TopStart)
                .padding(12.dp)
                .size(10.dp)
                .background(TodayHoney, CircleShape),
        )
        Text(
            formatDuration(waffle.durationMs),
            color = Color.White,
            style = MaterialTheme.typography.labelSmall,
            modifier = Modifier
                .align(Alignment.TopEnd)
                .padding(10.dp)
                .background(Color.Black.copy(alpha = 0.3f), RoundedCornerShape(8.dp))
                .padding(horizontal = 6.dp, vertical = 2.dp),
        )
        Column(
            Modifier
                .align(Alignment.BottomStart)
                .padding(14.dp),
        ) {
            Text(
                waffle.author.name,
                color = Color.White,
                style = MaterialTheme.typography.titleSmall,
            )
            if (groupName != null) {
                Text(
                    groupName,
                    color = Color.White.copy(alpha = 0.85f),
                    style = MaterialTheme.typography.bodySmall,
                )
            }
        }
    }
}

// Your turn is one grouped list, as Material 3 does it: the ends are rounded
// more than the seams in between (archive-and-android.html).
private fun groupShape(index: Int, count: Int): RoundedCornerShape {
    val r = 6.dp
    val edge = 22.dp
    return when {
        count == 1 -> RoundedCornerShape(edge)
        index == 0 -> RoundedCornerShape(topStart = edge, topEnd = edge, bottomStart = r, bottomEnd = r)
        index == count - 1 -> RoundedCornerShape(topStart = r, topEnd = r, bottomStart = edge, bottomEnd = edge)
        else -> RoundedCornerShape(r)
    }
}

@Composable
private fun TurnRow(
    store: WaffleStore,
    turn: Turn,
    shape: RoundedCornerShape,
    onRecord: () -> Unit,
    onOpen: () -> Unit,
) {
    val conversation = turn.conversation
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 16.dp, vertical = 1.5.dp)
            .clip(shape)
            .background(MaterialTheme.colorScheme.surfaceContainer)
            .clickable(onClick = onOpen)
            .padding(start = 12.dp, end = 10.dp, top = 8.dp, bottom = 8.dp),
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
            )
            // Both lines wrap rather than cut off: a long group name or
            // "Already sent · 11:26 pm there" on a narrow phone stays readable.
            Text(
                turnSubtitle(turn, store.zone),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
        }
        WafflePrimaryButton(onClick = onRecord, useAccent = true) {
            Box(
                Modifier
                    .size(8.dp)
                    .background(Rec, CircleShape),
            )
            Text("Record", modifier = Modifier.padding(start = 6.dp))
        }
    }
}

@Composable
private fun QuietDay(today: TodayData, myZone: ZoneId) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 30.dp)
            .padding(top = 46.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Image(
            painterResource(R.drawable.sippy_mug),
            contentDescription = null,
            modifier = Modifier.size(114.dp, 131.dp).rotate(-5f),
        )
        Text(
            "That’s it for today.",
            style = MaterialTheme.typography.headlineSmall.copy(fontFamily = FontFamily.Serif),
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(top = 20.dp),
        )
        Text(
            nextDueText(today, myZone),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(top = 6.dp),
        )
    }
}

@Composable
private fun RecentRow(store: WaffleStore, recent: List<Waffle>, onPlay: (List<String>) -> Unit) {
    LazyRow(
        contentPadding = PaddingValues(horizontal = 20.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        items(recent, key = { it.id }) { waffle ->
            val conversation = store.conversation(waffle.conversationId)
            Column(
                modifier = Modifier
                    .width(62.dp)
                    .clickable { onPlay(listOf(waffle.id)) },
            ) {
                VideoThumbnail(
                    waffle.localPath,
                    Modifier
                        .fillMaxWidth()
                        .height(88.dp),
                    corner = 13.dp,
                )
                Text(
                    conversation?.title.orEmpty(),
                    style = MaterialTheme.typography.labelSmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    fontSize = 10.sp,
                    modifier = Modifier.padding(top = 4.dp),
                )
            }
        }
    }
}
