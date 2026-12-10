package app.waffle.android.ui.media

import android.Manifest
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.SystemClock
import android.provider.Settings
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.camera.view.PreviewView
import androidx.compose.foundation.BorderStroke
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import app.waffle.android.BuildConfig
import app.waffle.android.data.Conversation
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.localTimeThere
import app.waffle.android.ui.components.FlipCameraIcon
import app.waffle.android.ui.theme.Rec
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

// Record is one tap away and nothing else: front camera, the conversation, how
// long is left, the shutter. What was recorded is reviewed before it is sent, so
// there is no need for a preview, filters or a gallery
// (design/sketches/main-loop.html, phone 4).
@Composable
fun RecordScreen(
    store: WaffleStore,
    conversation: Conversation,
    onClose: () -> Unit,
    onSent: () -> Unit,
) {
    // A file, not a boolean: the review screen plays it back, and leaving without
    // sending deletes it, the same way notes die with the player.
    val recorded = remember { mutableStateOf<File?>(null) }
    val scope = rememberCoroutineScope()
    var sending by remember { mutableStateOf(false) }
    var problem by remember { mutableStateOf<String?>(null) }

    DisposableEffect(Unit) {
        onDispose { recorded.value?.delete() }
    }
    LightSystemBarIcons()

    val file = recorded.value
    if (file != null) {
        ReviewScreen(
            file = file,
            sending = sending,
            problem = problem,
            onRetake = {
                recorded.value = null
                file.delete()
            },
            onSend = { durationMs, width, height ->
                if (sending) return@ReviewScreen
                sending = true
                problem = null
                scope.launch {
                    // Handing the file to the core's cache keeps it; the screen no
                    // longer owns it and must not delete it on the way out.
                    val added = store.addLocalWaffle(
                        conversationID = conversation.id,
                        file = file,
                        durationMs = durationMs,
                        aspectWidth = width,
                        aspectHeight = height,
                    )
                    sending = false
                    if (added) {
                        recorded.value = null
                        onSent()
                    } else {
                        problem = "That waffle could not be saved. Try sending it again."
                    }
                }
            },
        )
        return
    }

    CameraStage(conversation, store, onRecorded = { recorded.value = it }, onClose = onClose)
}

@Composable
private fun CameraStage(
    conversation: Conversation,
    store: WaffleStore,
    onRecorded: (File) -> Unit,
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    val lifecycleOwner = context.lifecycleOwnerOrNull()
    var cameraGranted by remember { mutableStateOf(context.isGranted(Manifest.permission.CAMERA)) }
    var micGranted by remember { mutableStateOf(context.isGranted(Manifest.permission.RECORD_AUDIO)) }
    val launcher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        // Ask the system rather than read the result: "don't ask again" and a
        // grant made in Settings both arrive here with nothing useful in the map.
        cameraGranted = context.isGranted(Manifest.permission.CAMERA)
        micGranted = context.isGranted(Manifest.permission.RECORD_AUDIO)
    }
    LaunchedEffect(Unit) {
        if (!cameraGranted) {
            launcher.launch(
                arrayOf(Manifest.permission.CAMERA, Manifest.permission.RECORD_AUDIO),
            )
        }
    }
    // Back from Settings, the camera should just appear; no second trip through
    // the screen.
    DisposableEffect(lifecycleOwner) {
        val owner = lifecycleOwner
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                cameraGranted = context.isGranted(Manifest.permission.CAMERA)
                micGranted = context.isGranted(Manifest.permission.RECORD_AUDIO)
            }
        }
        owner?.lifecycle?.addObserver(observer)
        onDispose { owner?.lifecycle?.removeObserver(observer) }
    }

    if (!cameraGranted) {
        StageMessage(
            title = "Waffle needs the camera",
            detail = "Allow camera access to record a waffle. The microphone is optional: " +
                "the video can go without sound.",
            onClose = onClose,
        ) {
            OutlinedButton(
                onClick = {
                    context.startActivity(
                        Intent(
                            Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                            Uri.fromParts("package", context.packageName, null),
                        ).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
                    )
                },
                colors = ButtonDefaults.outlinedButtonColors(contentColor = Color.White),
                border = BorderStroke(1.dp, Color.White.copy(alpha = 0.6f)),
            ) {
                Text("Open settings")
            }
        }
        return
    }

    val owner = lifecycleOwner
    if (owner == null) {
        NoCameraMessage(conversation, onRecorded, onClose)
        return
    }
    val controller = remember {
        CameraController(context.applicationContext, owner, onRecorded)
    }
    val previewView = remember {
        PreviewView(context).apply {
            scaleType = PreviewView.ScaleType.FILL_CENTER
            implementationMode = PreviewView.ImplementationMode.COMPATIBLE
        }
    }
    LaunchedEffect(controller, controller.lensFacing) {
        controller.bind(previewView.surfaceProvider)
    }
    DisposableEffect(controller) {
        onDispose { controller.unbind() }
    }

    var elapsed by remember { mutableLongStateOf(0L) }
    LaunchedEffect(controller.recording) {
        if (!controller.recording) {
            elapsed = 0L
            return@LaunchedEffect
        }
        val startedAt = SystemClock.elapsedRealtime()
        while (true) {
            elapsed = (SystemClock.elapsedRealtime() - startedAt).coerceAtMost(MAX_RECORDING_MS)
            delay(100L)
        }
    }

    if (controller.noCamera) {
        NoCameraMessage(conversation, onRecorded, onClose)
        return
    }

    Box(
        Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        AndroidView(factory = { previewView }, modifier = Modifier.fillMaxSize())
        // The same shade the player wears, so the chip, the timer and the white
        // ring read over whatever the camera is pointed at.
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
                .fillMaxWidth()
                .statusBarsPadding()
                .padding(8.dp),
        ) {
            IconButton(
                onClick = onClose,
                modifier = Modifier
                    .align(Alignment.CenterStart)
                    .size(34.dp)
                    .background(Color.Black.copy(alpha = 0.25f), CircleShape),
            ) {
                Icon(
                    Icons.Filled.Close,
                    contentDescription = "Close",
                    tint = Color.White,
                    modifier = Modifier.size(18.dp),
                )
            }
            ConversationChip(
                store = store,
                conversation = conversation,
                modifier = Modifier.align(Alignment.Center),
            )
        }
        Column(
            modifier = Modifier
                .align(Alignment.BottomCenter)
                .fillMaxWidth()
                .navigationBarsPadding()
                .padding(horizontal = 24.dp, vertical = 18.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(16.dp),
        ) {
            controller.problem?.let { problem ->
                Text(
                    problem,
                    color = Color.White,
                    style = MaterialTheme.typography.bodySmall,
                    textAlign = TextAlign.Center,
                )
            }
            Timer(elapsed)
            Box(Modifier.fillMaxWidth()) {
                Shutter(
                    recording = controller.recording,
                    modifier = Modifier.align(Alignment.Center),
                    onClick = {
                        if (controller.recording) {
                            controller.stop()
                        } else {
                            controller.start(withAudio = micGranted)
                        }
                    },
                )
                // Only worth showing when there is another lens to turn to.
                if (controller.canFlip && controller.ready && !controller.recording) {
                    IconButton(
                        onClick = { controller.flip() },
                        modifier = Modifier
                            .align(Alignment.CenterEnd)
                            .size(42.dp)
                            .background(Color.Black.copy(alpha = 0.28f), CircleShape),
                    ) {
                        Icon(
                            FlipCameraIcon,
                            contentDescription = "Flip camera",
                            tint = Color.White,
                            modifier = Modifier.size(20.dp),
                        )
                    }
                }
            }
        }
    }
}

/// "Anna · 5:43 pm there", or the group's name. Not a control: it is there to be
/// sure about who will get this, not to change it. One recording goes to one
/// conversation (design/README.md).
@Composable
private fun ConversationChip(
    store: WaffleStore,
    conversation: Conversation,
    modifier: Modifier = Modifier,
) {
    val peer = conversation.members.firstOrNull()
    val label = if (conversation.kind == Conversation.Kind.Direct && peer != null) {
        listOfNotNull(conversation.title, localTimeThere(peer, store.zone)).joinToString(" · ")
    } else {
        conversation.title
    }
    Text(
        label,
        color = Color.White,
        style = MaterialTheme.typography.labelLarge,
        modifier = modifier
            .clip(RoundedCornerShape(14.dp))
            .background(Color.Black.copy(alpha = 0.4f))
            .padding(horizontal = 12.dp, vertical = 6.dp),
    )
}

@Composable
private fun Timer(elapsed: Long) {
    Row(verticalAlignment = Alignment.Bottom) {
        Text(
            clock(elapsed),
            color = Color.White,
            style = MaterialTheme.typography.headlineSmall,
        )
        Text(
            " / ${clock(MAX_RECORDING_MS)}",
            color = Color.White.copy(alpha = 0.6f),
            style = MaterialTheme.typography.titleSmall,
            modifier = Modifier.padding(start = 4.dp, bottom = 2.dp),
        )
    }
}

private fun clock(millis: Long): String {
    val seconds = millis / 1000
    return "%d:%02d".format(seconds / 60, seconds % 60)
}

@Composable
private fun Shutter(recording: Boolean, modifier: Modifier = Modifier, onClick: () -> Unit) {
    Box(
        modifier = modifier
            .size(74.dp)
            .clip(CircleShape)
            .border(4.dp, Color.White, CircleShape)
            .clickable(onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        Box(
            Modifier
                .size(if (recording) 30.dp else 58.dp)
                .clip(if (recording) RoundedCornerShape(7.dp) else CircleShape)
                .background(Rec),
        )
    }
}

@Composable
private fun NoCameraMessage(
    conversation: Conversation,
    onRecorded: (File) -> Unit,
    onClose: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    StageMessage(
        title = "No camera on this device",
        detail = "Record your waffle for ${conversation.title} on a phone with a camera, " +
            "then it lands right here.",
        onClose = onClose,
    ) {
        // Debug builds only, and only here: without a lens the walk through
        // Record -> Review -> Send would stop at this screen on a simulator.
        if (BuildConfig.DEBUG) {
            Button(
                colors = ButtonDefaults.buttonColors(
                    containerColor = Color.White,
                    contentColor = Color.Black,
                ),
                onClick = {
                    scope.launch {
                        val file = newRecordingFile(context)
                        val copied = withContext(Dispatchers.IO) {
                            runCatching {
                                context.assets.open(DEMO_CLIP_ASSET).use { input ->
                                    file.outputStream().use { output -> input.copyTo(output) }
                                }
                                true
                            }.getOrDefault(false)
                        }
                        if (copied) onRecorded(file) else file.delete()
                    }
                },
            ) {
                Text("Use a demo clip")
            }
        }
    }
}

@Composable
private fun StageMessage(
    title: String,
    detail: String,
    onClose: () -> Unit,
    actions: @Composable ColumnScope.() -> Unit,
) {
    Box(
        Modifier
            .fillMaxSize()
            .background(Color.Black),
    ) {
        IconButton(
            onClick = onClose,
            modifier = Modifier
                .align(Alignment.TopStart)
                .statusBarsPadding()
                .padding(8.dp),
        ) {
            Icon(Icons.Filled.Close, contentDescription = "Close", tint = Color.White)
        }
        Column(
            modifier = Modifier
                .align(Alignment.Center)
                .padding(horizontal = 32.dp),
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Text(title, color = Color.White, style = MaterialTheme.typography.titleMedium)
            Text(
                detail,
                color = Color.White.copy(alpha = 0.7f),
                style = MaterialTheme.typography.bodyMedium,
                textAlign = TextAlign.Center,
            )
            actions()
        }
    }
}

private fun Context.isGranted(permission: String): Boolean =
    ContextCompat.checkSelfPermission(this, permission) == PackageManager.PERMISSION_GRANTED
