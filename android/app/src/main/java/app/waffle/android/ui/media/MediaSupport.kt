package app.waffle.android.ui.media

import android.app.Activity
import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.content.ContextWrapper
import android.net.Uri
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
import androidx.compose.material3.Icon
import androidx.compose.material3.minimumInteractiveComponentSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp
import androidx.core.view.WindowCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.LifecycleOwner
import app.waffle.android.sample.Waffle
import java.io.File

// The bits the player, the camera and the review screen all need: where a clip
// comes from, where a new one goes, and the black-screen chrome.

/// A waffle's clip: a bundled demo asset ("anna.mp4") or a file this app
/// recorded (a file URI). Media3 reads assets through the "asset:///" scheme
/// with the app's own AssetDataSource.
internal fun Waffle.mediaUri(): Uri =
    if (source.contains("://")) Uri.parse(source) else Uri.parse("asset:///$source")

/// Recordings live in the app's own storage and are never shared: with no
/// backend yet, a waffle is a file on this phone until the process dies.
internal fun newRecordingFile(context: Context): File =
    File(File(context.filesDir, "recordings").apply { mkdirs() }, "waffle-${System.currentTimeMillis()}.mp4")

/// The close X the black screens share: a 36dp disc, so it sits inside the safe
/// area instead of hanging off the edge, on a dim plate that reads over any
/// picture (design/ui-build.md, "Polish (round 1c)").
@Composable
internal fun CloseDisc(onClick: () -> Unit, modifier: Modifier = Modifier) {
    Box(
        modifier = modifier
            .minimumInteractiveComponentSize()
            .size(36.dp)
            .clip(CircleShape)
            .background(Color.Black.copy(alpha = 0.35f), CircleShape)
            .clickable(role = Role.Button, onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        Icon(
            Icons.Filled.Close,
            contentDescription = "Close",
            tint = Color.White,
            modifier = Modifier.size(18.dp),
        )
    }
}

/// Copy text out of a media screen. Android 13+ shows its own confirmation, so
/// the app never adds a toast on top of it.
internal fun copyToClipboard(context: Context, text: String) {
    val manager = context.getSystemService(ClipboardManager::class.java) ?: return
    manager.setPrimaryClip(ClipData.newPlainText("Waffle notes", text))
}

/// The media screens are black edge to edge, so their system bars need light
/// icons; the rest of the app is paper and needs dark ones. The theme sets the
/// dark ones, so these screens hand them back on the way out instead of leaving
/// the whole app with white clock text.
@Composable
internal fun LightSystemBarIcons() {
    val view = LocalView.current
    val owner = view.context.lifecycleOwnerOrNull()
    DisposableEffect(view, owner) {
        val window = (view.context as? Activity)?.window ?: return@DisposableEffect onDispose {}
        val controller = WindowCompat.getInsetsController(window, view)
        val status = controller.isAppearanceLightStatusBars
        val navigation = controller.isAppearanceLightNavigationBars
        fun applyLight() {
            controller.isAppearanceLightStatusBars = false
            controller.isAppearanceLightNavigationBars = false
        }
        applyLight()
        // Coming back from Settings (a permission trip, say) the system has put
        // the app's own appearance back, so it is applied again on resume.
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) applyLight()
        }
        owner?.lifecycle?.addObserver(observer)
        onDispose {
            owner?.lifecycle?.removeObserver(observer)
            controller.isAppearanceLightStatusBars = status
            controller.isAppearanceLightNavigationBars = navigation
        }
    }
}

/// The activity that hosts the composition, as a lifecycle owner: the player
/// pauses when the app goes to the background and the camera binds to it, both
/// of which need one, and neither needs a new dependency to find it.
internal fun Context.lifecycleOwnerOrNull(): LifecycleOwner? = when (this) {
    is LifecycleOwner -> this
    is ContextWrapper -> baseContext.lifecycleOwnerOrNull()
    else -> null
}
