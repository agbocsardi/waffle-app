package app.waffle.android.ui.components

import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import kotlinx.coroutines.delay

// A wait shorter than this reads as instant, and a spinner flashed for a few
// frames only makes it feel slow; most of the app's local loads finish inside it.
private const val SHOW_AFTER_MS = 400L

/// A centred spinner for a whole screen that is still loading, shown only once
/// the wait has lasted long enough to be noticed, and faded in when it is.
@Composable
fun LoadingIndicator(modifier: Modifier = Modifier) {
    var show by remember { mutableStateOf(false) }
    LaunchedEffect(Unit) {
        delay(SHOW_AFTER_MS)
        show = true
    }
    Box(modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
        AnimatedVisibility(visible = show, enter = fadeIn(tween(200))) {
            CircularProgressIndicator()
        }
    }
}
