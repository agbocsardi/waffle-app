package app.waffle.android.ui.components

import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.StrokeCap
import androidx.compose.ui.graphics.StrokeJoin
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathBuilder
import androidx.compose.ui.graphics.vector.path
import androidx.compose.ui.unit.dp

// The two navigation glyphs the Material icon set does not have. They are drawn
// from the paths in the sketches (design/sketches/main-loop.html) and tinted by
// the Icon composable like any other icon.
private fun strokedIcon(name: String, block: PathBuilder.() -> Unit): ImageVector =
    ImageVector.Builder(
        name = name,
        defaultWidth = 24.dp,
        defaultHeight = 24.dp,
        viewportWidth = 24f,
        viewportHeight = 24f,
    ).apply {
        path(
            stroke = SolidColor(Color.Black),
            strokeLineWidth = 1.9f,
            strokeLineCap = StrokeCap.Round,
            strokeLineJoin = StrokeJoin.Round,
            pathBuilder = block,
        )
    }.build()

/// Today: a sunshine, as sketched.
val TodayIcon: ImageVector by lazy {
    strokedIcon("Today") {
        moveTo(8f, 12f)
        arcToRelative(4f, 4f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = 8f, dy1 = 0f)
        arcToRelative(4f, 4f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = -8f, dy1 = 0f)
        moveTo(12f, 3f)
        verticalLineToRelative(2f)
        moveTo(12f, 19f)
        verticalLineToRelative(2f)
        moveTo(3f, 12f)
        horizontalLineToRelative(2f)
        moveTo(19f, 12f)
        horizontalLineToRelative(2f)
        moveTo(5.6f, 5.6f)
        lineTo(7f, 7f)
        moveTo(17f, 17f)
        lineTo(18.4f, 18.4f)
        moveTo(5.6f, 18.4f)
        lineTo(7f, 17f)
        moveTo(17f, 7f)
        lineTo(18.4f, 5.6f)
    }
}

/// Friends: two people, as sketched.
val FriendsIcon: ImageVector by lazy {
    strokedIcon("Friends") {
        moveTo(5.8f, 8f)
        arcToRelative(3.2f, 3.2f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = 6.4f, dy1 = 0f)
        arcToRelative(3.2f, 3.2f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = -6.4f, dy1 = 0f)
        moveTo(3f, 19f)
        curveToRelative(0.8f, -3.2f, 3.2f, -5f, 6f, -5f)
        curveToRelative(2.8f, 0f, 5.2f, 1.8f, 6f, 5f)
        moveTo(14.5f, 9f)
        arcToRelative(2.5f, 2.5f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = 5f, dy1 = 0f)
        arcToRelative(2.5f, 2.5f, 0f, isMoreThanHalf = true, isPositiveArc = true, dx1 = -5f, dy1 = 0f)
        moveTo(16.5f, 14f)
        curveToRelative(2.3f, 0.2f, 3.9f, 1.8f, 4.5f, 4.5f)
    }
}

/// A box with an arrow leaving it: this opens the system browser, not a screen.
val OpenInNewIcon: ImageVector by lazy {
    strokedIcon("OpenInNew") {
        moveTo(14f, 4f)
        horizontalLineToRelative(6f)
        verticalLineToRelative(6f)
        moveTo(20f, 4f)
        lineTo(11f, 13f)
        moveTo(18f, 14f)
        verticalLineToRelative(5f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = -1f, dy1 = 1f)
        horizontalLineTo(5f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = -1f, dy1 = -1f)
        verticalLineTo(7f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = 1f, dy1 = -1f)
        horizontalLineToRelative(5f)
    }
}

/// Two overlapping squares: copy the notes out of the player.
val CopyIcon: ImageVector by lazy {
    strokedIcon("Copy") {
        moveTo(9f, 8f)
        horizontalLineToRelative(11f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = 1f, dy1 = 1f)
        verticalLineToRelative(11f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = -1f, dy1 = 1f)
        horizontalLineTo(9f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = -1f, dy1 = -1f)
        verticalLineTo(9f)
        arcToRelative(1f, 1f, 0f, isMoreThanHalf = false, isPositiveArc = true, dx1 = 1f, dy1 = -1f)
        moveTo(16f, 8f)
        verticalLineTo(5f)
        arcToRelative(2f, 2f, 0f, isMoreThanHalf = false, isPositiveArc = false, dx1 = -2f, dy1 = -2f)
        horizontalLineTo(5f)
        arcToRelative(2f, 2f, 0f, isMoreThanHalf = false, isPositiveArc = false, dx1 = -2f, dy1 = 2f)
        verticalLineToRelative(9f)
        arcToRelative(2f, 2f, 0f, isMoreThanHalf = false, isPositiveArc = false, dx1 = 2f, dy1 = 2f)
        horizontalLineToRelative(2f)
    }
}

/// Two arrows chasing each other: swap between the front and back cameras.
val FlipCameraIcon: ImageVector by lazy {
    strokedIcon("FlipCamera") {
        moveTo(4f, 9f)
        curveToRelative(1.2f, -3.6f, 4.6f, -6f, 8.2f, -6f)
        curveToRelative(2.3f, 0f, 4.4f, 1f, 5.8f, 2.5f)
        lineTo(20f, 8f)
        moveTo(20f, 15f)
        curveToRelative(-1.2f, 3.6f, -4.6f, 6f, -8.2f, 6f)
        curveToRelative(-2.3f, 0f, -4.4f, -1f, -5.8f, -2.5f)
        lineTo(4f, 16f)
        moveTo(20f, 4f)
        verticalLineToRelative(4f)
        horizontalLineToRelative(-4f)
        moveTo(4f, 20f)
        verticalLineToRelative(-4f)
        horizontalLineToRelative(4f)
    }
}
