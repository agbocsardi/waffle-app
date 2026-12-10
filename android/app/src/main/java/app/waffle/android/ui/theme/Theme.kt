package app.waffle.android.ui.theme

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext

// Honey means "new" and nothing else; Rec means record and nothing else. Both
// stay fixed whatever the scheme, so the two signals keep their meaning
// (design/README.md).
val Honey = Color(0xFFE39B2D)
val Rec = Color(0xFFE5483B)

// The fallback scheme is seeded from honey: warm browns for actions and a
// paper-like surface, so a phone without dynamic colour still looks like
// Waffle (design/ui-build.md).
private val LightColors = lightColorScheme(
    primary = Color(0xFF855400),
    onPrimary = Color(0xFFFFFFFF),
    primaryContainer = Color(0xFFFFDDB5),
    onPrimaryContainer = Color(0xFF2A1800),
    secondary = Color(0xFF6E5B3F),
    onSecondary = Color(0xFFFFFFFF),
    secondaryContainer = Color(0xFFF9DFBB),
    onSecondaryContainer = Color(0xFF271904),
    tertiary = Color(0xFF4F6351),
    onTertiary = Color(0xFFFFFFFF),
    tertiaryContainer = Color(0xFFD2E8D4),
    onTertiaryContainer = Color(0xFF0C1F13),
    error = Color(0xFFBA1A1A),
    onError = Color(0xFFFFFFFF),
    errorContainer = Color(0xFFFFDAD6),
    onErrorContainer = Color(0xFF410002),
    background = Color(0xFFFFF8F3),
    onBackground = Color(0xFF201B16),
    surface = Color(0xFFFFF8F3),
    onSurface = Color(0xFF201B16),
    surfaceVariant = Color(0xFFF0E0CF),
    onSurfaceVariant = Color(0xFF51443A),
    outline = Color(0xFF84746A),
    outlineVariant = Color(0xFFD5C3B4),
    scrim = Color(0xFF000000),
    inverseSurface = Color(0xFF362F2A),
    inverseOnSurface = Color(0xFFFBEEE3),
    inversePrimary = Color(0xFFFFB95C),
    surfaceDim = Color(0xFFE1D8CF),
    surfaceBright = Color(0xFFFFF8F3),
    surfaceContainerLowest = Color(0xFFFFFFFF),
    surfaceContainerLow = Color(0xFFFFF2E8),
    surfaceContainer = Color(0xFFF7ECE1),
    surfaceContainerHigh = Color(0xFFF1E6DB),
    surfaceContainerHighest = Color(0xFFEBE0D5),
)

private val DarkColors = darkColorScheme(
    primary = Color(0xFFFFB95C),
    onPrimary = Color(0xFF452B00),
    primaryContainer = Color(0xFF624000),
    onPrimaryContainer = Color(0xFFFFDDB5),
    secondary = Color(0xFFDCC3A0),
    onSecondary = Color(0xFF3D2F17),
    secondaryContainer = Color(0xFF55452B),
    onSecondaryContainer = Color(0xFFF9DFBB),
    tertiary = Color(0xFFB6CCB9),
    onTertiary = Color(0xFF223527),
    tertiaryContainer = Color(0xFF384B3D),
    onTertiaryContainer = Color(0xFFD2E8D4),
    error = Color(0xFFFFB4AB),
    onError = Color(0xFF690005),
    errorContainer = Color(0xFF93000A),
    onErrorContainer = Color(0xFFFFDAD6),
    background = Color(0xFF17120C),
    onBackground = Color(0xFFEBE0D5),
    surface = Color(0xFF17120C),
    onSurface = Color(0xFFEBE0D5),
    surfaceVariant = Color(0xFF51443A),
    onSurfaceVariant = Color(0xFFD5C3B4),
    outline = Color(0xFF9D8C80),
    outlineVariant = Color(0xFF51443A),
    scrim = Color(0xFF000000),
    inverseSurface = Color(0xFFEBE0D5),
    inverseOnSurface = Color(0xFF362F2A),
    inversePrimary = Color(0xFF855400),
    surfaceDim = Color(0xFF17120C),
    surfaceBright = Color(0xFF3A342E),
    surfaceContainerLowest = Color(0xFF120D08),
    surfaceContainerLow = Color(0xFF201B16),
    surfaceContainer = Color(0xFF241F19),
    surfaceContainerHigh = Color(0xFF2F2923),
    surfaceContainerHighest = Color(0xFF3A342E),
)

// WaffleTheme takes the wallpaper's palette on Android 12+ and falls back to the
// honey scheme, keeping honey and rec as the app's own two signals either way.
@Composable
fun WaffleTheme(
    darkTheme: Boolean = isSystemInDarkTheme(),
    content: @Composable () -> Unit,
) {
    val colorScheme = when {
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S -> {
            val context = LocalContext.current
            if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
        }
        darkTheme -> DarkColors
        else -> LightColors
    }
    MaterialTheme(colorScheme = colorScheme, content = content)
}
