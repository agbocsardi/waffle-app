package app.waffle.android.ui.theme

import androidx.compose.material3.Typography
import androidx.compose.ui.unit.sp

// Material 3's default tracking is tuned for brand-sized hero type, and on a
// phone it leaves body text looking airy and wide. Waffle's type sits tight:
// normal tracking for reading text, a little negative for titles, more for the
// large sizes where the extra space is most visible (design/ui-build.md).
private val bodyTracking = 0.sp
private val titleTracking = (-0.25).sp
private val displayTracking = (-0.5).sp

private val base = Typography()

val WaffleTypography: Typography = base.copy(
    displayLarge = base.displayLarge.copy(letterSpacing = displayTracking),
    displayMedium = base.displayMedium.copy(letterSpacing = displayTracking),
    displaySmall = base.displaySmall.copy(letterSpacing = displayTracking),
    headlineLarge = base.headlineLarge.copy(letterSpacing = displayTracking),
    headlineMedium = base.headlineMedium.copy(letterSpacing = displayTracking),
    headlineSmall = base.headlineSmall.copy(letterSpacing = displayTracking),
    titleLarge = base.titleLarge.copy(letterSpacing = titleTracking),
    titleMedium = base.titleMedium.copy(letterSpacing = titleTracking),
    titleSmall = base.titleSmall.copy(letterSpacing = titleTracking),
    bodyLarge = base.bodyLarge.copy(letterSpacing = bodyTracking),
    bodyMedium = base.bodyMedium.copy(letterSpacing = bodyTracking),
    bodySmall = base.bodySmall.copy(letterSpacing = bodyTracking),
    labelLarge = base.labelLarge.copy(letterSpacing = bodyTracking),
    labelMedium = base.labelMedium.copy(letterSpacing = bodyTracking),
    labelSmall = base.labelSmall.copy(letterSpacing = bodyTracking),
)
