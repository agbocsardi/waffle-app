package app.waffle.android.ui.media

import android.content.Context
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.text.input.KeyboardActionHandler
import androidx.compose.foundation.text.input.TextFieldLineLimits
import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.foundation.text.input.clearText
import androidx.compose.foundation.text.input.rememberTextFieldState
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.withFrameMillis
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.drawBehind
import androidx.compose.ui.focus.onFocusChanged
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.VideoSize
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.source.DefaultMediaSourceFactory
import androidx.media3.exoplayer.source.MediaSource as ExoMediaSource
import androidx.media3.ui.compose.PlayerSurface
import androidx.media3.ui.compose.state.rememberPresentationState
import app.waffle.android.data.Conversation
import app.waffle.android.data.Waffle
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.formatDuration
import app.waffle.android.data.recordedTimeText
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.CopyIcon
import app.waffle.android.ui.components.VideoPoster
import app.waffle.android.ui.components.WaffleSecondaryButton
import app.waffle.android.ui.theme.Honey
import java.time.Duration
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/// One line of notes, stamped with where the video was when it was typed and,
/// for a group, who was on screen.
data class Note(val stamp: String, val text: String, val sender: String)

/// SingleItemPlayerState owns one ExoPlayer instance across the playlist and
/// swaps MediaSources lazily as each item is opened, so long remote playlists
/// never block first playback on fetching all N records upfront and a failure
/// on one item never aborts the rest.
class PlayerState(context: Context) {
    val player: ExoPlayer

    var positionMs by mutableLongStateOf(0L)
        private set
    var durationMs by mutableLongStateOf(0L)
        private set
    var playing by mutableStateOf(false)
        private set
    var itemEnded by mutableStateOf(false)
        private set
    var playbackError by mutableStateOf<String?>(null)
        private set

    private var released = false

    private val listener = object : Player.Listener {
        override fun onIsPlayingChanged(isPlaying: Boolean) {
            playing = isPlaying
        }

        override fun onVideoSizeChanged(videoSize: VideoSize) {
            player.videoScalingMode = if (videoSize.height >= videoSize.width) {
                C.VIDEO_SCALING_MODE_SCALE_TO_FIT_WITH_CROPPING
            } else {
                C.VIDEO_SCALING_MODE_SCALE_TO_FIT
            }
        }

        override fun onPlayerError(error: PlaybackException) {
            playbackError = error.cause?.message ?: error.message ?: "Playback failed."
        }
    }

    init {
        player = ExoPlayer.Builder(context).build().apply {
            setAudioAttributes(
                AudioAttributes.Builder()
                    .setContentType(C.AUDIO_CONTENT_TYPE_MOVIE)
                    .setUsage(C.USAGE_MEDIA)
                    .build(),
                true,
            )
            addListener(listener)
        }
    }

    fun playSource(source: ExoMediaSource) {
        if (released) return
        playbackError = null
        itemEnded = false
        positionMs = 0L
        durationMs = 0L
        player.setMediaSource(source)
        player.prepare()
        player.playWhenReady = true
    }

    fun stopCurrent() {
        if (released) return
        player.stop()
        player.clearMediaItems()
        playing = false
        itemEnded = false
    }

    fun tick() {
        if (released) return
        positionMs = player.currentPosition.coerceAtLeast(0L)
        durationMs = player.duration.takeIf { it > 0L } ?: 0L
        if (player.playbackState == Player.STATE_ENDED && !itemEnded) {
            itemEnded = true
        }
    }

    fun togglePlay() {
        when {
            player.playbackState == Player.STATE_ENDED -> {
                itemEnded = false
                player.seekToDefaultPosition()
                player.play()
            }
            player.isPlaying -> player.pause()
            else -> player.play()
        }
    }

    fun play() = player.play()

    fun pause() = player.pause()

    fun release() {
        released = true
        player.release()
    }
}

@Composable
fun PlayerScreen(
    ids: List<String>,
    store: WaffleStore,
    pauseWhileTyping: Boolean,
    onClose: () -> Unit,
    onRecord: (Conversation) -> Unit,
    onPlayConversation: (Conversation) -> Unit,
) {
    val context = LocalContext.current
    var loaded by remember(ids) { mutableStateOf(store.wafflesNow(ids)) }
    LaunchedEffect(ids) { if (loaded == null) loaded = store.waffles(ids) }
    val items = loaded
    if (items == null) {
        Box(Modifier.fillMaxSize().background(Color.Black))
        return
    }
    if (items.isEmpty()) {
        LaunchedEffect(Unit) { onClose() }
        return
    }

    val state = remember(items) { PlayerState(context.applicationContext) }
    val lifecycleOwner = context.lifecycleOwnerOrNull()
    val notes = remember { mutableStateListOf<Note>() }
    val field = rememberTextFieldState()
    val focusManager = LocalFocusManager.current
    val scope = rememberCoroutineScope()

    var currentIndex by remember(items) { mutableIntStateOf(0) }
    var retryNonce by remember(items) { mutableIntStateOf(0) }
    var loadingItem by remember(items) { mutableStateOf(true) }
    var openError by remember(items) { mutableStateOf<String?>(null) }
    var typingFrom by remember { mutableStateOf<Pair<Int, Long>?>(null) }
    var pausedForTyping by remember { mutableStateOf(false) }
    var copied by remember { mutableStateOf(false) }
    var showAfter by rememberSaveable { mutableStateOf(false) }

    LightSystemBarIcons()

    DisposableEffect(state) {
        onDispose { state.release() }
    }

    DisposableEffect(lifecycleOwner, state) {
        val owner = lifecycleOwner
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) state.pause()
        }
        owner?.lifecycle?.addObserver(observer)
        onDispose { owner?.lifecycle?.removeObserver(observer) }
    }

    // Lazily open ONLY the currently active item so long playlists start on
    // the first item immediately and a failure on one item never blocks others.
    LaunchedEffect(items, currentIndex, retryNonce) {
        val waffle = items[currentIndex.coerceIn(items.indices)]
        loadingItem = true
        openError = null
        state.stopCurrent()

        val sourceResult: Result<ExoMediaSource> = if (waffle.isEncryptedRemote) {
            store.openRemoteMedia(waffle.id).mapCatching { coreSource ->
                withContext(Dispatchers.IO) {
                    encryptedHlsMediaSource(coreSource, uriHost = "waffle-$currentIndex")
                }
            }
        } else if (waffle.localPath.isNotBlank()) {
            val progressive = DefaultMediaSourceFactory(context.applicationContext)
                .createMediaSource(MediaItem.fromUri(waffle.mediaUri()))
            Result.success(progressive)
        } else {
            Result.failure(IllegalStateException("This video cannot be played on this device."))
        }

        loadingItem = false
        sourceResult.onSuccess { mediaSource ->
            state.playSource(mediaSource)
        }.onFailure { err ->
            openError = err.message ?: "Couldn’t open video."
        }
    }

    LaunchedEffect(state) {
        while (true) {
            if (state.playing) withFrameMillis {} else delay(100L)
            state.tick()
        }
    }

    val addNotes: () -> Unit = {
        val text = field.text.toString().trim()
        if (text.isNotEmpty()) {
            val (index, position) = typingFrom ?: (currentIndex to state.positionMs)
            notes += Note(
                stamp = formatDuration(Duration.ofMillis(position)),
                text = text,
                sender = items[index.coerceIn(items.indices)].author.name,
            )
            field.clearText()
            typingFrom = currentIndex to state.positionMs
        }
    }
    val submit = {
        addNotes()
        focusManager.clearFocus()
    }

    val advanceNext: (Boolean) -> Unit = { markCurrentSeen ->
        addNotes()
        if (markCurrentSeen) {
            store.markSeen(listOf(items[currentIndex].id))
        }
        if (currentIndex + 1 < items.size) {
            currentIndex++
        } else {
            showAfter = true
        }
    }

    val goPrevious: () -> Unit = {
        if (currentIndex > 0) {
            addNotes()
            currentIndex--
        }
    }

    LaunchedEffect(state.itemEnded) {
        if (state.itemEnded) {
            advanceNext(true)
        }
    }

    val waffle = items[currentIndex.coerceIn(items.indices)]
    val conversation = store.conversation(waffle.conversationId)
    val close = {
        addNotes()
        if (notes.isEmpty()) {
            onClose()
        } else {
            state.pause()
            showAfter = true
        }
    }
    val copyNotes = {
        if (notes.isNotEmpty()) {
            copyToClipboard(context, notes.joinToString("\n") { "${it.stamp} ${it.text}" })
            copied = true
            scope.launch {
                delay(1500L)
                copied = false
            }
        }
    }

    Box(
        Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        PlayerSurface(state.player, Modifier.fillMaxSize())
        val presentation = rememberPresentationState(state.player)
        if (presentation.coverSurface && waffle.localPath.isNotBlank()) {
            VideoPoster(waffle.localPath, Modifier.fillMaxSize())
        }
        Box(
            Modifier
                .fillMaxSize()
                .background(
                    Brush.verticalGradient(
                        colorStops = arrayOf(
                            0f to Color.Black.copy(alpha = 0.35f),
                            0.22f to Color.Transparent,
                            0.5f to Color.Transparent,
                            1f to Color.Black.copy(alpha = 0.55f),
                        ),
                    ),
                ),
        )
        Box(
            Modifier
                .fillMaxSize()
                .pointerInput(state, currentIndex, items.size) {
                    detectTapGestures { offset ->
                        val width = size.width
                        when {
                            offset.x < width / 3f -> goPrevious()
                            offset.x > width * 2f / 3f -> if (currentIndex + 1 < items.size) {
                                advanceNext(!loadingItem && openError == null && state.playbackError == null)
                            }
                            else -> state.togglePlay()
                        }
                    }
                },
        )
        if (loadingItem || openError != null || state.playbackError != null) {
            val message = openError ?: state.playbackError ?: "Opening video…"
            Column(
                modifier = Modifier
                    .align(Alignment.Center)
                    .padding(horizontal = 28.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text(message, color = Color.White, style = MaterialTheme.typography.bodyMedium)
                if (openError != null || state.playbackError != null) {
                    Row(horizontalArrangement = Arrangement.spacedBy(10.dp)) {
                        WaffleSecondaryButton(onClick = { retryNonce++ }, onDark = true) {
                            Text("Retry")
                        }
                        if (currentIndex + 1 < items.size) {
                            WaffleSecondaryButton(onClick = { advanceNext(false) }, onDark = true) {
                                Text("Skip")
                            }
                        }
                    }
                }
            }
        }
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .statusBarsPadding()
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Segments(items, currentIndex, { state.positionMs }, { state.durationMs })
            Row(verticalAlignment = Alignment.CenterVertically) {
                Avatar(waffle.author.name, waffle.author.photoPath, 30.dp)
                Column(
                    Modifier
                        .weight(1f)
                        .padding(start = 10.dp),
                ) {
                    Text(
                        waffle.author.name,
                        color = Color.White,
                        style = MaterialTheme.typography.titleSmall,
                    )
                    Text(
                        listOfNotNull(
                            recordedTimeText(waffle, store.zone),
                            formatDuration(waffle.durationMs),
                        ).joinToString(" · "),
                        color = Color.White.copy(alpha = 0.7f),
                        style = MaterialTheme.typography.bodySmall,
                    )
                }
                CloseDisc(onClick = close)
            }
        }
        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .fillMaxWidth()
                .imePadding()
                .navigationBarsPadding()
                .padding(horizontal = 12.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(6.dp),
        ) {
            notes.forEach { note -> NotePill(note) }
            NoteField(
                field = field,
                onSubmit = submit,
                onCopy = copyNotes,
                copied = copied,
                canCopy = notes.isNotEmpty(),
                onFocusChange = { focused ->
                    if (focused) {
                        typingFrom = currentIndex to state.positionMs
                        if (pauseWhileTyping) {
                            state.pause()
                            pausedForTyping = true
                        }
                    } else if (pausedForTyping) {
                        state.play()
                        pausedForTyping = false
                    }
                },
            )
        }
        if (showAfter && conversation != null) {
            AfterSheet(
                store = store,
                conversation = conversation,
                notes = notes.toList(),
                onDismiss = onClose,
                onRecord = { onRecord(conversation) },
                onPlayConversation = onPlayConversation,
            )
        }
    }
}

@Composable
private fun Segments(
    waffles: List<Waffle>,
    index: Int,
    positionMs: () -> Long,
    durationMs: () -> Long,
) {
    Row(
        modifier = Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.spacedBy(3.dp),
    ) {
        waffles.forEachIndexed { i, waffle ->
            val length = waffle.durationMs.coerceAtLeast(1000L).toFloat()
            val fill = {
                when {
                    i < index -> 1f
                    i > index -> 0f
                    else -> {
                        val duration = durationMs()
                        val total = if (duration > 0L) duration.toFloat() else length
                        (positionMs() / total).coerceIn(0f, 1f)
                    }
                }
            }
            Box(
                Modifier
                    .weight(length)
                    .height(3.dp)
                    .clip(RoundedCornerShape(2.dp))
                    .background(Color.White.copy(alpha = 0.3f))
                    .drawBehind {
                        drawRect(Color.White, size = Size(size.width * fill(), size.height))
                    },
            )
        }
    }
}

@Composable
private fun NotePill(note: Note) {
    Row(
        modifier = Modifier
            .clip(RoundedCornerShape(14.dp))
            .background(Color.Black.copy(alpha = 0.34f))
            .padding(horizontal = 12.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(
            note.stamp,
            color = Color.White.copy(alpha = 0.55f),
            style = MaterialTheme.typography.labelMedium,
        )
        Text(
            note.text,
            color = Color.White,
            style = MaterialTheme.typography.bodyMedium,
            modifier = Modifier.padding(start = 8.dp),
        )
    }
}

@Composable
private fun NoteField(
    field: TextFieldState,
    onSubmit: () -> Unit,
    onCopy: () -> Unit,
    copied: Boolean,
    canCopy: Boolean,
    onFocusChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clip(RoundedCornerShape(22.dp))
            .background(Color.White.copy(alpha = 0.16f))
            .border(1.dp, Color.White.copy(alpha = 0.22f), RoundedCornerShape(22.dp))
            .padding(start = 14.dp, end = 4.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Box(
            Modifier
                .weight(1f)
                .padding(vertical = 12.dp),
        ) {
            if (field.text.isEmpty()) {
                Text(
                    "Add a note",
                    color = Color.White.copy(alpha = 0.5f),
                    style = MaterialTheme.typography.bodyLarge,
                )
            }
            BasicTextField(
                state = field,
                modifier = Modifier
                    .fillMaxWidth()
                    .onFocusChanged { onFocusChange(it.isFocused) },
                textStyle = MaterialTheme.typography.bodyLarge.copy(color = Color.White),
                cursorBrush = SolidColor(Honey),
                lineLimits = TextFieldLineLimits.SingleLine,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Send),
                onKeyboardAction = KeyboardActionHandler { onSubmit() },
            )
        }
        if (copied) {
            Text(
                "Copied",
                color = Color.White,
                style = MaterialTheme.typography.labelLarge,
                modifier = Modifier.padding(horizontal = 12.dp),
            )
        } else {
            IconButton(
                onClick = onCopy,
                enabled = canCopy,
                modifier = Modifier
                    .size(30.dp)
                    .background(Color.White.copy(alpha = 0.18f), CircleShape),
            ) {
                Icon(
                    CopyIcon,
                    contentDescription = "Copy notes",
                    tint = Color.White.copy(alpha = if (canCopy) 0.9f else 0.35f),
                    modifier = Modifier.size(15.dp),
                )
            }
        }
    }
}
