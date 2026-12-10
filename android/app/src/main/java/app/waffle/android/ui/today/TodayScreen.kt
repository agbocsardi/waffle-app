package app.waffle.android.ui.today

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
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.carousel.HorizontalMultiBrowseCarousel
import androidx.compose.material3.carousel.rememberCarouselState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import app.waffle.android.sample.Conversation
import app.waffle.android.sample.SampleStore
import app.waffle.android.sample.Waffle
import app.waffle.android.sample.formatDate
import app.waffle.android.sample.formatDuration
import app.waffle.android.sample.formatWeekday
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.AvatarStack
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.theme.Honey
import app.waffle.android.ui.theme.Rec

// Today is the whole app on most days: what came in on top, who I owe a waffle
// below, and nothing else. A quiet day says when the next one is instead
// (design/sketches/main-loop.html, archive-and-android.html).
@Composable
fun TodayScreen(
    store: SampleStore,
    onOpenSettings: () -> Unit,
    onPlay: (List<String>) -> Unit,
    onRecord: (Conversation) -> Unit,
    onOpenConversation: (Conversation) -> Unit,
) {
    val new = store.newWaffles
    val turn = store.yourTurn
    LazyColumn(
        modifier = Modifier.fillMaxSize(),
        contentPadding = PaddingValues(bottom = 28.dp),
    ) {
        item { Header(store, onOpenSettings) }
        if (store.isQuietDay) {
            item { QuietDay(store) }
            val recent = store.recent(8)
            if (recent.isNotEmpty()) {
                item { SectionLabel("Last week", "Rewatch") }
                item { RecentRow(store, recent, onPlay) }
            }
        } else {
            if (new.isNotEmpty()) {
                item { SectionLabel("New", "${new.size} to watch") }
                item { NewCarousel(store, new, onPlay) }
            }
            if (turn.isNotEmpty()) {
                item { SectionLabel("Your turn", null) }
                itemsIndexed(turn, key = { _, conversation -> conversation.id }) { index, conversation ->
                    TurnRow(
                        store = store,
                        conversation = conversation,
                        shape = groupShape(index, turn.size),
                        onRecord = { onRecord(conversation) },
                        onOpen = { onOpenConversation(conversation) },
                    )
                }
            }
        }
    }
}

@Composable
private fun Header(store: SampleStore, onOpenSettings: () -> Unit) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 20.dp, end = 20.dp, top = 10.dp, bottom = 6.dp),
        verticalAlignment = Alignment.Bottom,
    ) {
        Column(Modifier.weight(1f)) {
            Text(
                formatDate(store.today),
                style = MaterialTheme.typography.bodyMedium,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Text(formatWeekday(store.today), style = MaterialTheme.typography.headlineMedium)
        }
        Avatar(
            name = store.me.name,
            photoPath = store.me.photoPath,
            size = 36.dp,
            modifier = Modifier
                .clip(CircleShape)
                .clickable(onClick = onOpenSettings),
        )
    }
}

@Composable
private fun SectionLabel(title: String, detail: String?) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 20.dp, end = 20.dp, top = 16.dp, bottom = 8.dp),
        verticalAlignment = Alignment.Bottom,
    ) {
        Text(title, style = MaterialTheme.typography.titleMedium)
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
private fun NewCarousel(store: SampleStore, new: List<Waffle>, onPlay: (List<String>) -> Unit) {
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
            onClick = { onPlay(store.unseenIn(waffle.conversationId).map { it.id }) },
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
        VideoThumbnail(waffle.source, Modifier.fillMaxSize(), corner = 26.dp)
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
                .background(Honey, CircleShape),
        )
        Text(
            formatDuration(waffle.duration),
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
    store: SampleStore,
    conversation: Conversation,
    shape: RoundedCornerShape,
    onRecord: () -> Unit,
    onOpen: () -> Unit,
) {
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
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
            Text(
                store.subtitle(conversation),
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                // "Already sent · 11:26 pm there" is a long line on a narrow
                // phone; two lines keep the local time readable rather than
                // cutting it off.
                maxLines = 2,
                overflow = TextOverflow.Ellipsis,
            )
        }
        WafflePrimaryButton(onClick = onRecord) {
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
private fun QuietDay(store: SampleStore) {
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(horizontal = 30.dp)
            .padding(top = 46.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        WaffleGlyph()
        Text(
            "All caught up",
            style = MaterialTheme.typography.titleLarge,
            modifier = Modifier.padding(top = 20.dp),
        )
        Text(
            nextDueText(store),
            style = MaterialTheme.typography.bodyMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(top = 6.dp),
        )
    }
}

private fun nextDueText(store: SampleStore): String {
    val next = store.nextDue ?: return "No waffle days are set yet."
    return "Next waffles on ${formatWeekday(next.day)}\nwith ${andList(next.conversations.map { it.title })}."
}

private fun andList(items: List<String>): String = when (items.size) {
    0 -> ""
    1 -> items.first()
    else -> items.dropLast(1).joinToString(", ") + " and " + items.last()
}

@Composable
private fun WaffleGlyph() {
    val shape = RoundedCornerShape(5.dp)
    Column(
        modifier = Modifier
            .background(MaterialTheme.colorScheme.surfaceContainer, RoundedCornerShape(18.dp))
            .padding(10.dp),
        verticalArrangement = Arrangement.spacedBy(5.dp),
    ) {
        repeat(3) { row ->
            Row(horizontalArrangement = Arrangement.spacedBy(5.dp)) {
                repeat(3) { column ->
                    Box(
                        Modifier
                            .size(18.dp)
                            .clip(shape)
                            .background(if ((row * 3 + column) % 2 == 1) Honey.copy(alpha = 0.45f) else Honey),
                    )
                }
            }
        }
    }
}

@Composable
private fun RecentRow(store: SampleStore, recent: List<Waffle>, onPlay: (List<String>) -> Unit) {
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
                    waffle.source,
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
