package app.waffle.android.ui.onboarding

import app.waffle.android.ui.theme.SippyTheme
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.SheetValue
import androidx.compose.material3.rememberBottomSheetState
import androidx.compose.runtime.Composable
import app.waffle.android.ui.components.WafflePrimaryButton
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp

private data class Point(val title: String, val body: String)

private val points = listOf(
    Point("One account, many apps", "Same kind of account as Bluesky. Got one? You're set."),
    Point(
        "You choose where it lives",
        "Eurosky, Bluesky or another provider keeps it. Move any time.",
    ),
    Point(
        "Your videos stay yours",
        "Stored in your account. Only the conversation can watch them.",
    ),
    Point("No separate Sippy account", "Sign in with your provider. Sippy doesn’t run an account server."),
)

// The same four points reachable from every first-run screen, because the
// account model is the one thing worth explaining before signing in
// (design/sketches/welcome.html).
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun AccountsExplainerSheet(onDismiss: () -> Unit) = SippyTheme {
    ModalBottomSheet(
        onDismissRequest = onDismiss,
        containerColor = MaterialTheme.colorScheme.surface,
        // These sheets are short enough to open at full height: no half state to
        // drag out of before the button is reachable.
        sheetState = rememberBottomSheetState(
            initialValue = SheetValue.Hidden,
            enabledValues = setOf(SheetValue.Hidden, SheetValue.Expanded),
        ),
    ) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .padding(horizontal = 24.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(14.dp),
        ) {
            Text("How accounts work", style = MaterialTheme.typography.headlineSmall)
            points.forEachIndexed { index, point ->
                Row(horizontalArrangement = Arrangement.spacedBy(12.dp)) {
                    Surface(
                        shape = CircleShape,
                        color = MaterialTheme.colorScheme.primaryContainer,
                        modifier = Modifier.size(26.dp),
                    ) {
                        Box(contentAlignment = Alignment.Center) {
                            Text(
                                "${index + 1}",
                                style = MaterialTheme.typography.labelLarge,
                                color = MaterialTheme.colorScheme.onPrimaryContainer,
                            )
                        }
                    }
                    Column {
                        Text(
                            point.title,
                            style = MaterialTheme.typography.titleSmall,
                            fontWeight = FontWeight.SemiBold,
                        )
                        Text(
                            point.body,
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
            WafflePrimaryButton(onClick = onDismiss, useAccent = true, modifier = Modifier.fillMaxWidth()) {
                Text("Got it")
            }
        }
    }
}
