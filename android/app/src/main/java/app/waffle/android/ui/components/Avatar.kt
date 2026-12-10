package app.waffle.android.ui.components

import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.util.LruCache
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.produceState
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import app.waffle.android.sample.Person
import kotlin.math.absoluteValue
import kotlin.math.max
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext

// People without a photo get their initial on a colour that follows the name, so
// the same person looks the same everywhere (design/ui-build.md).
private val avatarColors = listOf(
    Color(0xFFC97B63),
    Color(0xFF6E8BB0),
    Color(0xFFB08BB5),
    Color(0xFF7C9A7E),
    Color(0xFF9A8574),
    Color(0xFFD2A24C),
)

fun avatarColor(name: String): Color = avatarColors[name.hashCode().absoluteValue % avatarColors.size]

@Composable
fun Avatar(
    name: String,
    photoPath: String?,
    size: Dp,
    modifier: Modifier = Modifier,
) {
    Box(
        modifier = modifier
            .size(size)
            .clip(CircleShape)
            .background(avatarColor(name)),
        contentAlignment = Alignment.Center,
    ) {
        val photo = rememberPhoto(photoPath)
        if (photo != null) {
            Image(
                bitmap = photo,
                contentDescription = null,
                contentScale = ContentScale.Crop,
                modifier = Modifier.size(size),
            )
        } else {
            Text(
                text = name.trim().take(1).uppercase(),
                color = Color.White,
                style = MaterialTheme.typography.titleMedium.copy(fontSize = (size.value * 0.4f).sp),
            )
        }
    }
}

// A group stacks its first two members, like the sketches: one top left, a
// smaller one over its bottom right corner, ringed in the surface colour. The
// front avatar is smaller than the back one so both initials stay readable
// instead of the second covering the first (design/ui-build.md, "Polish").
@Composable
fun AvatarStack(people: List<Person>, size: Dp, modifier: Modifier = Modifier) {
    val shown = people.take(2)
    val back = size * 0.66f
    val front = size * 0.54f
    Box(modifier = modifier.size(size)) {
        shown.forEachIndexed { index, person ->
            Avatar(
                name = person.name,
                photoPath = person.photoPath,
                size = if (index == 0) back else front,
                modifier = Modifier
                    .align(if (index == 0) Alignment.TopStart else Alignment.BottomEnd)
                    .border(2.dp, MaterialTheme.colorScheme.background, CircleShape),
            )
        }
    }
}

// Photos are decoded once and kept: a profile photo is a file in app storage, so
// re-decoding a phone-sized image on every recomposition would stutter for no
// gain.
private object PhotoCache {
    private val cache = LruCache<String, ImageBitmap>(8)

    fun peek(path: String): ImageBitmap? = cache.get(path)

    fun get(path: String): ImageBitmap? {
        peek(path)?.let { return it }
        val decoded = decodeSampled(path) ?: return null
        val image = decoded.asImageBitmap()
        cache.put(path, image)
        return image
    }

    private fun decodeSampled(path: String): Bitmap? {
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeFile(path, bounds)
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return null
        var sample = 1
        while (max(bounds.outWidth, bounds.outHeight) / (sample * 2) >= 256) sample *= 2
        return BitmapFactory.decodeFile(path, BitmapFactory.Options().apply { inSampleSize = sample })
    }
}

@Composable
private fun rememberPhoto(path: String?): ImageBitmap? {
    if (path == null) return null
    val state = produceState(initialValue = PhotoCache.peek(path), key1 = path) {
        if (value == null) value = withContext(Dispatchers.IO) { PhotoCache.get(path) }
    }
    return state.value
}
