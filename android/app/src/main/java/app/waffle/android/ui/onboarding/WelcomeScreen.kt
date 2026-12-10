package app.waffle.android.ui.onboarding

import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.tooling.preview.Preview
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import app.waffle.android.ui.components.VideoThumbnail
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import app.waffle.android.ui.theme.Honey
import app.waffle.android.ui.theme.WaffleTheme

// The logo is a placeholder: three of the waffle grid's nine tiles are clips, the
// rest are honey, which is the whole idea in one square (design/sketches/welcome.html).
private val HoneyLight = Color(0xFFF0CF97)

private enum class MosaicTile { Honey, HoneyLight, Anna, Leo, Mia }

private val mosaicTiles = listOf(
    MosaicTile.HoneyLight, MosaicTile.Anna, MosaicTile.Honey,
    MosaicTile.Honey, MosaicTile.HoneyLight, MosaicTile.Leo,
    MosaicTile.Mia, MosaicTile.Honey, MosaicTile.HoneyLight,
)

private const val TILE = 58f

@Composable
fun WelcomeScreen(
    onSignIn: () -> Unit,
    onCreateAccount: () -> Unit,
    onHowAccountsWork: () -> Unit,
) {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .safeDrawingPadding()
            .padding(horizontal = 20.dp, vertical = 24.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Spacer(Modifier.weight(0.6f))
        WaffleMosaic()
        Spacer(Modifier.height(26.dp))
        Text(
            "Waffle",
            fontSize = 34.sp,
            fontWeight = FontWeight.ExtraBold,
            letterSpacing = (-0.5).sp,
        )
        Spacer(Modifier.height(8.dp))
        Text(
            "A short video for each friend, once a week.",
            style = MaterialTheme.typography.bodyLarge,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
            modifier = Modifier.padding(horizontal = 14.dp),
        )
        Spacer(Modifier.weight(1f))
        WafflePrimaryButton(onClick = onSignIn, modifier = Modifier.fillMaxWidth()) {
            Text("Sign in")
        }
        Spacer(Modifier.height(10.dp))
        WaffleSecondaryButton(onClick = onCreateAccount, modifier = Modifier.fillMaxWidth()) {
            Text("Create an account")
        }
        TextButton(onClick = onHowAccountsWork) {
            Text("How accounts work")
        }
    }
}

@Composable
private fun WaffleMosaic() {
    Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
        mosaicTiles.chunked(3).forEach { row ->
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                row.forEach { tile -> MosaicCell(tile) }
            }
        }
    }
}

@Composable
private fun MosaicCell(tile: MosaicTile) {
    val size = TILE.dp
    val shape = RoundedCornerShape(16.dp)
    when (tile) {
        MosaicTile.Anna -> VideoThumbnail("anna.mp4", Modifier.size(size), corner = 16.dp)
        MosaicTile.Leo -> VideoThumbnail("leo.mp4", Modifier.size(size), corner = 16.dp)
        MosaicTile.Mia -> VideoThumbnail("mia.mp4", Modifier.size(size), corner = 16.dp)
        MosaicTile.Honey -> Spacer(
            Modifier
                .size(size)
                .clip(shape)
                .background(Honey),
        )
        MosaicTile.HoneyLight -> Spacer(
            Modifier
                .size(size)
                .clip(shape)
                .background(HoneyLight),
        )
    }
}

@Preview
@Composable
private fun WelcomeScreenPreview() {
    WaffleTheme { WelcomeScreen(onSignIn = {}, onCreateAccount = {}, onHowAccountsWork = {}) }
}
