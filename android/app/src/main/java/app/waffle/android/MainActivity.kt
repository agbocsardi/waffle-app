package app.waffle.android

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.tooling.preview.Preview

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge()
        setContent {
            MaterialTheme {
                Surface(Modifier.fillMaxSize()) {
                    WaffleHome()
                }
            }
        }
    }
}

@Composable
fun WaffleHome() {
    Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
        Text("Wednesday Waffle", style = MaterialTheme.typography.headlineLarge)
    }
}

@Preview
@Composable
private fun WaffleHomePreview() {
    MaterialTheme { WaffleHome() }
}
