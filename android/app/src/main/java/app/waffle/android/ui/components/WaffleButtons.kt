package app.waffle.android.ui.components

import android.graphics.BlurMaskFilter
import android.graphics.Paint
import androidx.compose.animation.core.Spring
import androidx.compose.animation.core.animateFloatAsState
import androidx.compose.animation.core.spring
import androidx.compose.foundation.LocalIndication
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.interaction.collectIsPressedAsState
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.CornerSize
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.ExperimentalMaterial3ExpressiveApi
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ProvideTextStyle
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.draw.CacheDrawScope
import androidx.compose.ui.draw.drawWithCache
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Brush
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Outline
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.Shape
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.asAndroidPath
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.drawIntoCanvas
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.graphics.lerp
import androidx.compose.ui.graphics.nativeCanvas
import androidx.compose.ui.graphics.toArgb
import androidx.compose.ui.hapticfeedback.HapticFeedbackType
import androidx.compose.ui.platform.LocalHapticFeedback
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.Density
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.LayoutDirection
import androidx.compose.ui.unit.dp
import app.waffle.android.ui.theme.Rec

// One set of buttons for the whole app. The sketches give buttons a body, not a
// flat fill: a light-to-dark vertical gradient, a hairline of light along the
// top edge, a soft coloured shadow and a springy press that also morphs the
// corners from a pill towards a rounded rectangle, as Material 3 Expressive
// does (design/ui-build.md, "Polish (round 1c)").

/// A button's colours: what it is filled with, what is written on it, an
/// optional hairline border, and the colour its shadow borrows.
private data class WaffleButtonStyle(
    val container: Color,
    val content: Color,
    val border: Color? = null,
    val shade: Color = container,
    val elevation: Dp = 4.dp,
)

@Composable
private fun WafflePrimaryStyle(onDark: Boolean, useAccent: Boolean): WaffleButtonStyle {
    val colors = MaterialTheme.colorScheme
    return if (onDark) {
        // Over video the scheme's ink would vanish; white on black is the mark
        // the sketches use there.
        WaffleButtonStyle(container = Color.White, content = Color(0xFF1D1C1A), shade = Color.Black)
    } else if (useAccent) {
        WaffleButtonStyle(container = colors.primary, content = colors.onPrimary)
    } else {
        WaffleButtonStyle(container = colors.onSurface, content = colors.surface, shade = colors.onSurface)
    }
}

@Composable
private fun WaffleRecordStyle(): WaffleButtonStyle =
    WaffleButtonStyle(container = Rec, content = Color.White, shade = Rec)

@Composable
private fun WaffleSecondaryStyle(onDark: Boolean = false): WaffleButtonStyle {
    val colors = MaterialTheme.colorScheme
    return if (onDark) {
        WaffleButtonStyle(
            container = Color.Black.copy(alpha = 0.35f),
            content = Color.White,
            border = Color.White.copy(alpha = 0.55f),
            shade = Color.Black,
            elevation = 2.dp,
        )
    } else {
        WaffleButtonStyle(
            container = colors.surfaceContainerHigh,
            content = colors.onSurface,
            border = colors.outlineVariant,
            shade = colors.onSurface,
            elevation = 2.dp,
        )
    }
}

@Composable
fun WafflePrimaryButton(
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    onDark: Boolean = false,
    useAccent: Boolean = false,
    content: @Composable RowScope.() -> Unit,
) = WaffleButton(onClick, WafflePrimaryStyle(onDark, useAccent), modifier, enabled, content)

@Composable
fun WaffleRecordButton(
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    content: @Composable RowScope.() -> Unit,
) = WaffleButton(onClick, WaffleRecordStyle(), modifier, enabled, content)

@Composable
fun WaffleSecondaryButton(
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    onDark: Boolean = false,
    content: @Composable RowScope.() -> Unit,
) = WaffleButton(onClick, WaffleSecondaryStyle(onDark), modifier, enabled, content)

@OptIn(ExperimentalMaterial3ExpressiveApi::class)
@Composable
private fun WaffleButton(
    onClick: () -> Unit,
    style: WaffleButtonStyle,
    modifier: Modifier,
    enabled: Boolean,
    content: @Composable RowScope.() -> Unit,
) {
    val interaction = remember { MutableInteractionSource() }
    val pressed by interaction.collectIsPressedAsState()
    val haptics = LocalHapticFeedback.current

    // The pressed shape is the token's smaller corner, not a darker fill: the
    // button presses into the surface like a key.
    val morph by animateFloatAsState(
        targetValue = if (pressed && enabled) 1f else 0f,
        animationSpec = spring(
            dampingRatio = Spring.DampingRatioNoBouncy,
            stiffness = Spring.StiffnessMedium,
        ),
        label = "buttonShape",
    )
    val scale by animateFloatAsState(
        targetValue = if (pressed && enabled) 0.97f else 1f,
        animationSpec = spring(
            dampingRatio = Spring.DampingRatioMediumBouncy,
            stiffness = Spring.StiffnessMediumLow,
        ),
        label = "buttonScale",
    )
    val shapes = ButtonDefaults.shapes()
    val shape = remember(shapes, morph) { MorphShape(shapes.shape, shapes.pressedShape, morph) }

    LaunchedEffect(pressed) {
        if (pressed && enabled) haptics.performHapticFeedback(HapticFeedbackType.ContextClick)
    }

    val container = if (enabled) style.container else style.container.copy(alpha = 0.45f)
    val contentColor = if (enabled) style.content else style.content.copy(alpha = 0.6f)

    // propagateMinConstraints lets a button that was given a width (fillMaxWidth
    // or a weight in a row) fill it, while one that was not still wraps its
    // label instead of stretching across the screen.
    Box(
        modifier = modifier
            .graphicsLayer {
                scaleX = scale
                scaleY = scale
            },
        propagateMinConstraints = true,
    ) {
        // The shadow is drawn, not asked of the platform: a spot shadow at 4dp
        // is a grey slab on a paper background, while the sketches want the
        // button's own colour bleeding out softly under it.
        if (enabled && style.elevation > 0.dp) {
            Box(
                Modifier
                    .matchParentSize()
                    .drawWithCache {
                        // The blurred path and its paint are built once per
                        // size and shape, not on every frame the list scrolls.
                        val shadow = softShadow(shape, style.shade)
                        onDrawBehind { drawSoftShadow(shadow) }
                    },
            )
        }
        Row(
            modifier = Modifier
                .clip(shape)
                .background(
                    // 8% lighter at the top, so the surface catches light.
                    Brush.verticalGradient(listOf(container.lighten(0.08f), container)),
                )
                .then(
                    if (style.border != null) {
                        Modifier.border(1.dp, style.border, shape)
                    } else {
                        Modifier
                    },
                )
                .drawWithContent {
                    drawContent()
                    // A one-pixel highlight along the top edge; the clip trims
                    // it where the corners curve away.
                    drawLine(
                        color = Color.White.copy(alpha = 0.28f),
                        start = Offset(0f, 0.5.dp.toPx()),
                        end = Offset(size.width, 0.5.dp.toPx()),
                        strokeWidth = 1.dp.toPx(),
                        cap = StrokeCap.Round,
                    )
                }
                .clickable(
                    interactionSource = interaction,
                    indication = LocalIndication.current,
                    enabled = enabled,
                    role = Role.Button,
                    onClick = onClick,
                )
                .defaultMinSize(minHeight = 48.dp)
                .padding(horizontal = 20.dp, vertical = 12.dp),
            horizontalArrangement = Arrangement.Center,
            verticalAlignment = Alignment.CenterVertically,
        ) {
            CompositionLocalProvider(LocalContentColor provides contentColor) {
                ProvideTextStyle(MaterialTheme.typography.labelLarge.copy(color = contentColor)) {
                    content()
                }
            }
        }
    }
}

/// The button's silhouette and the paint that blurs it: a soft shadow in the
/// button's own colour rather than the platform's grey elevation slab
/// (design/ui-build.md, "Polish (round 1c)").
private class SoftShadow(val path: android.graphics.Path, val paint: Paint, val drop: Float)

private fun CacheDrawScope.softShadow(shape: Shape, shade: Color): SoftShadow {
    val outline = shape.createOutline(size, layoutDirection, this)
    val path = when (outline) {
        is Outline.Rounded -> Path().apply { addRoundRect(outline.roundRect) }
        is Outline.Rectangle -> Path().apply { addRect(outline.rect) }
        is Outline.Generic -> outline.path
    }
    val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        color = shade.toArgb()
        // About 19% of the button colour, blurred the way the sketches show it.
        alpha = 48
        maskFilter = BlurMaskFilter(8.dp.toPx(), BlurMaskFilter.Blur.NORMAL)
    }
    return SoftShadow(path.asAndroidPath(), paint, 2.dp.toPx())
}

/// drawSoftShadow paints the silhouette, blurred, a couple of pixels down.
private fun DrawScope.drawSoftShadow(shadow: SoftShadow) {
    drawIntoCanvas { canvas ->
        canvas.save()
        canvas.translate(0f, shadow.drop)
        canvas.nativeCanvas.drawPath(shadow.path, shadow.paint)
        canvas.restore()
    }
}

/// MorphShape animates between the button's resting and pressed shapes. Both are
/// rounded rectangles in the Material 3 tokens, so the corner radii are all the
/// animation needs, whatever the button's size.
private class MorphShape(
    private val from: Shape,
    private val to: Shape,
    private val fraction: Float,
) : Shape {
    override fun createOutline(
        size: Size,
        layoutDirection: LayoutDirection,
        density: Density,
    ): Outline {
        val start = from as? RoundedCornerShape
        val end = to as? RoundedCornerShape
        if (start == null || end == null || fraction <= 0f) {
            return from.createOutline(size, layoutDirection, density)
        }
        if (fraction >= 1f) return to.createOutline(size, layoutDirection, density)
        fun corner(a: CornerSize, b: CornerSize): CornerSize {
            val fromPx = a.toPx(size, density)
            val toPx = b.toPx(size, density)
            return CornerSize(fromPx + (toPx - fromPx) * fraction)
        }
        return RoundedCornerShape(
            topStart = corner(start.topStart, end.topStart),
            topEnd = corner(start.topEnd, end.topEnd),
            bottomEnd = corner(start.bottomEnd, end.bottomEnd),
            bottomStart = corner(start.bottomStart, end.bottomStart),
        ).createOutline(size, layoutDirection, density)
    }
}

private fun Color.lighten(amount: Float): Color = lerp(this, Color.White, amount)
