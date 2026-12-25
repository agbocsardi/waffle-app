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

/// One resolved playlist entry: either a verified remote encrypted HLS source
/// opened via core OpenRemoteMedia or a local/demo progressive clip.
internal data class ResolvedWaffleMedia(
    val waffle: Waffle,
    val mediaSource: ExoMediaSource,
)

/// PlayerState owns the ExoPlayer and the little bit of state the screen draws:
/// which waffle is up, how far in it is, whether it is playing and whether the
/// list has finished. It is remembered by the screen and released with it, so
/// leaving the player never leaves a decoder running.
class PlayerState(
    context: Context,
    private val store: WaffleStore,
    val waffles: List<Waffle>,
    mediaSources: List<ExoMediaSource>,
) {
    val player: ExoPlayer

    var index by mutableStateOf(0)
        private set
    var positionMs by mutableStateOf(0L)
        private set
    var durationMs by mutableStateOf(0L)
        private set
    var playing by mutableStateOf(false)
        private set
    var ended by mutableStateOf(false)
        private set
    var playbackError by mutableStateOf<String?>(null)
        private set

    private var lastIndex = 0
    private var released = false

    private val listener = object : Player.Listener {
        // Finishing one waffle and moving to the next are the same event here:
        // everything between the old index and the new one has been watched or
        // skipped past, and either counts as seen (design/ui-build.md).
        override fun onMediaItemTransition(mediaItem: MediaItem?, reason: Int) {
            val now = player.currentMediaItemIndex
            if (now > lastIndex) {
                for (watched in lastIndex until now) markSeen(watched)
            }
            lastIndex = now
            index = now
            playbackError = null
        }

        override fun onIsPlayingChanged(isPlaying: Boolean) {
            playing = isPlaying
        }

        override fun onVideoSizeChanged(videoSize: VideoSize) {
            // ZOOM only ever for a portrait clip, where cropping keeps it full
            // bleed; a landscape clip fits with bars. Neither stretches.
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
            // A waffle has sound; taking audio focus pauses it when a call comes
            // in instead of talking over it.
            setAudioAttributes(
                AudioAttributes.Builder()
                    .setContentType(C.AUDIO_CONTENT_TYPE_MOVIE)
                    .setUsage(C.USAGE_MEDIA)
                    .build(),
                true,
            )
            setMediaSources(mediaSources)
            addListener(listener)
            prepare()
            playWhenReady = true
        }
    }

    /// Polled by the screen: ExoPlayer keeps its position in a plain field, so
    /// something has to copy it into Compose state for the bar and the stamps.
    fun tick() {
        if (released) return
        positionMs = player.currentPosition.coerceAtLeast(0L)
        durationMs = player.duration.takeIf { it > 0L } ?: 0L
        if (player.playbackState == Player.STATE_ENDED && !ended) {
            ended = true
            markSeen(lastIndex)
        }
    }

    fun togglePlay() {
        when {
            player.playbackState == Player.STATE_ENDED -> {
                player.seekToDefaultPosition()
                player.play()
            }
            player.isPlaying -> player.pause()
            else -> player.play()
        }
    }

    fun play() = player.play()

    fun pause() = player.pause()

    fun next() {
        if (!player.hasNextMediaItem()) return
        if (player.playbackState == Player.STATE_ENDED) player.seekToDefaultPosition()
        player.seekToNextMediaItem()
        player.play()
    }

    fun previous() {
        if (!player.hasPreviousMediaItem()) return
        player.seekToPreviousMediaItem()
        player.play()
    }

    fun release() {
        released = true
        player.release()
    }

    private fun markSeen(at: Int) {
        waffles.getOrNull(at)?.let { store.markSeen(listOf(it.id)) }
    }
}

// The player is a black full-screen stage: the clip, a segment bar and who sent
// it on top, notes and their field at the bottom, and nothing else
// (design/sketches/main-loop.html, phone 2).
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
    // The playlist is a core read: the route names waffles, the core returns
    // them in that order. It is fixed when the screen opens, because watching
    // marks waffles seen and playback must not restart as the cache moves on.
    // Waffles the screens just showed are already known, so the usual open
    // draws the player on its first frame; anything else is read from the core.
    var loaded by remember(ids) { mutableStateOf(store.wafflesNow(ids)) }
    LaunchedEffect(ids) { if (loaded == null) loaded = store.waffles(ids) }
    val items = loaded
    if (items == null) {
        Box(
            Modifier
                .fillMaxSize()
                .background(Color.Black),
        )
        return
    }
    if (items.isEmpty()) {
        // A stale link or nothing left to watch: leave rather than sit on a
        // black screen with no way out.
        LaunchedEffect(Unit) { onClose() }
        return
    }

    var retryNonce by remember(items) { mutableStateOf(0) }
    var resolved by remember(items, retryNonce) { mutableStateOf<List<ResolvedWaffleMedia>?>(null) }
    var openError by remember(items, retryNonce) { mutableStateOf<String?>(null) }

    LaunchedEffect(items, retryNonce) {
        openError = null
        val appContext = context.applicationContext
        val progressiveFactory = DefaultMediaSourceFactory(appContext)
        val built = mutableListOf<ResolvedWaffleMedia>()
        var failure: String? = null
        for ((idx, waffle) in items.withIndex()) {
            if (waffle.isEncryptedRemote) {
                val opened = store.openRemoteMedia(waffle.id)
                val coreSource = opened.getOrElse { err ->
                    failure = err.message ?: "Couldn’t open encrypted video."
                    break
                }
                val hls = withContext(Dispatchers.IO) {
                    encryptedHlsMediaSource(coreSource, uriHost = "waffle-$idx")
                }
                built += ResolvedWaffleMedia(waffle, hls)
            } else if (waffle.localPath.isNotBlank()) {
                val progressive = progressiveFactory.createMediaSource(MediaItem.fromUri(waffle.mediaUri()))
                built += ResolvedWaffleMedia(waffle, progressive)
            } else {
                failure = "This video cannot be played on this device."
                break
            }
        }
        if (failure != null) {
            openError = failure
        } else {
            resolved = built
        }
    }

    LightSystemBarIcons()

    val playable = resolved
    if (playable == null) {
        Box(
            Modifier
                .fillMaxSize()
                .background(Color.Black),
        ) {
            CloseDisc(
                onClick = onClose,
                modifier = Modifier
                    .align(Alignment.TopEnd)
                    .statusBarsPadding()
                    .padding(16.dp),
            )
            Column(
                modifier = Modifier
                    .align(Alignment.Center)
                    .padding(horizontal = 28.dp),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(12.dp),
            ) {
                Text(
                    openError ?: "Opening video…",
                    color = Color.White,
                    style = MaterialTheme.typography.bodyMedium,
                )
                if (openError != null) {
                    WaffleSecondaryButton(
                        onClick = { retryNonce++ },
                        onDark = true,
                    ) {
                        Text("Retry")
                    }
                }
            }
        }
        return
    }

    val state = remember(playable) {
        PlayerState(
            context = context.applicationContext,
            store = store,
            waffles = playable.map { it.waffle },
            mediaSources = playable.map { it.mediaSource },
        )
    }
    val lifecycleOwner = context.lifecycleOwnerOrNull()
    val notes = remember { mutableStateListOf<Note>() }
    val field = rememberTextFieldState()
    val focusManager = LocalFocusManager.current
    val scope = rememberCoroutineScope()
    // Where typing began: the waffle (index) and its playback position, so a
    // clip that ends mid-sentence does not move the note to the next sender.
    var typingFrom by remember { mutableStateOf<Pair<Int, Long>?>(null) }
    var pausedForTyping by remember { mutableStateOf(false) }
    var copied by remember { mutableStateOf(false) }
    var showAfter by rememberSaveable { mutableStateOf(false) }

    DisposableEffect(state) {
        onDispose { state.release() }
    }

    // Watching is foreground work: in the background the clip pauses where it is.
    DisposableEffect(lifecycleOwner, state) {
        val owner = lifecycleOwner
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_STOP) state.pause()
        }
        owner?.lifecycle?.addObserver(observer)
        onDispose { owner?.lifecycle?.removeObserver(observer) }
    }

    // Every frame while playing, so the bar moves smoothly rather than in
    // tenth-of-a-second steps. Only the bar's drawing reads the position, so
    // this redraws the bar and recomposes nothing.
    LaunchedEffect(state) {
        while (true) {
            if (state.playing) withFrameMillis {} else delay(100L)
            state.tick()
        }
    }

    // A line typed but not sent is still a note: whatever ends the run (the
    // last waffle finishing, the player moving on, the X) files it first, with
    // the stamp it was typed at, so it reaches the After sheet.
    val addNotes: () -> Unit = {
        val text = field.text.toString().trim()
        if (text.isNotEmpty()) {
            val (index, position) = typingFrom ?: (state.index to state.positionMs)
            notes += Note(
                stamp = formatDuration(Duration.ofMillis(position)),
                text = text,
                sender = items[index.coerceIn(items.indices)].author.name,
            )
            field.clearText()
            typingFrom = state.index to state.positionMs
        }
    }
    val submit = {
        addNotes()
        // Done also means "back to watching": dropping focus closes the keyboard
        // and, with pausing while typing on, starts the picture again.
        focusManager.clearFocus()
    }

    // One waffle ends and the next starts: the note being written belongs to
    // where typing began, so it is filed before the sender changes.
    LaunchedEffect(state.index) {
        if (field.text.isNotEmpty()) addNotes()
    }

    // The last waffle ended: the After sheet takes over. Nothing autoplays, so
    // the sheet is where this screen stops.
    LaunchedEffect(state.ended) {
        if (state.ended) {
            addNotes()
            showAfter = true
        }
    }

    val waffle = items[state.index.coerceIn(items.indices)]
    val conversation = store.conversation(waffle.conversationId)
    val close = {
        addNotes()
        if (notes.isEmpty()) {
            onClose()
        } else {
            // With notes to lose, closing asks first: the sheet is the only
            // place they can be copied or shared out of.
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
        // Until a waffle's first frame is on screen, its still stands in for
        // it, drawn the way the clip will be, so opening the player (or moving
        // to the next waffle) shows the picture at once instead of black.
        val presentation = rememberPresentationState(state.player)
        if (presentation.coverSurface && waffle.localPath.isNotBlank()) {
            VideoPoster(waffle.localPath, Modifier.fillMaxSize())
        }
        state.playbackError?.let { err ->
            Text(
                err,
                color = Color.White,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier
                    .align(Alignment.Center)
                    .padding(horizontal = 24.dp),
            )
        }
        // The shade keeps white chrome readable over a bright clip without
        // tinting the middle of the picture (design/sketches/main-loop.html).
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
                .pointerInput(state) {
                    detectTapGestures { offset ->
                        val width = size.width
                        when {
                            offset.x < width / 3f -> state.previous()
                            offset.x > width * 2f / 3f -> state.next()
                            else -> state.togglePlay()
                        }
                    }
                },
        )
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .statusBarsPadding()
                .padding(horizontal = 16.dp, vertical = 10.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            Segments(items, state.index, { state.positionMs }, { state.durationMs })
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
                        // The sender's clock only when it is not mine, then the
                        // clip's length as the sketch has it.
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
                        typingFrom = state.index to state.positionMs
                        if (pauseWhileTyping) {
                            state.pause()
                            pausedForTyping = true
                        }
                    } else if (pausedForTyping) {
                        state.play()
                        pausedForTyping = false
                    }
                    // Blur keeps the stamp: text typed here and filed by a clip
                    // ending still belongs to where it was typed.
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

// One segment per waffle, weighted by its length: a waffle that has been played
// is full, the one on screen fills as it plays. Several waffles read as one
// continuous thing rather than a counter.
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
            // Read while drawing, not composing: the position changes every
            // frame, and only this bar's pixels depend on it.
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
                // Honey is the app's one accent, and here it marks where the next
                // stamped line starts.
                cursorBrush = SolidColor(Honey),
                // One line per note: the keyboard's action files it and
                // clears the field, and Enter never inserts a newline.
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

