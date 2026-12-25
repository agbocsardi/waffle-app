package app.waffle.android.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.automirrored.filled.KeyboardArrowRight
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TimePicker
import androidx.compose.material3.TimePickerDialog
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.rememberTimePickerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalClipboardManager
import androidx.compose.ui.text.AnnotatedString
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import app.waffle.android.BuildConfig
import app.waffle.android.data.KeyringStatus
import app.waffle.android.data.Person
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.data.formatTime
import app.waffle.android.ui.theme.SippyTheme
import app.waffle.android.ui.components.Avatar
import java.net.URI
import kotlinx.coroutines.launch

// Settings is short on purpose: reminders that are stored but not sent yet,
// playback, and the account (design/sketches/settings.html). The reminder time
// is picked with the Material 3 clock, not typed.
@Composable
fun SettingsScreen(
    preferences: Preferences,
    me: Person,
    pdsUrl: String?,
    busy: Boolean,
    notice: String?,
    onOpenProfile: () -> Unit,
    onOpenEncryptedPlaybackTest: () -> Unit,
    onSignOut: () -> Unit,
    onBack: () -> Unit,
    store: WaffleStore? = null,
) = SippyTheme {
    var showTimePicker by remember { mutableStateOf(false) }
    val providerHost = remember(pdsUrl) {
        pdsUrl?.let { runCatching { URI(it).host }.getOrNull() }
    }

    Column(Modifier.fillMaxSize()) {
        TopAppBar(
            title = { Text("Settings") },
            navigationIcon = {
                IconButton(onClick = onBack) {
                    Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Back")
                }
            },
        )
        Column(
            modifier = Modifier
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                // Sign out is the last row: it clears the gesture bar instead
                // of running under it.
                .navigationBarsPadding()
                .padding(horizontal = 16.dp)
                .padding(bottom = 24.dp),
        ) {
            SettingsGroup {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable(onClick = onOpenProfile)
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(12.dp),
                ) {
                    Avatar(me.name, me.photoPath, 44.dp)
                    Column(Modifier.weight(1f)) {
                        Text(
                            me.name,
                            style = MaterialTheme.typography.titleSmall,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        Text(
                            "@${me.handle.orEmpty()} · ${zoneLabel(preferences.timeZone.id)}",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                    }
                    Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, contentDescription = null)
                }
            }

            SectionHeader("Notifications")
            SettingsGroup {
                SwitchRow(
                    title = "Check-in reminder",
                    subtitle = if (preferences.reminderEnabled) {
                        "On your check-in day"
                    } else {
                        "Off"
                    },
                    checked = preferences.reminderEnabled,
                    onCheckedChange = { preferences.reminderEnabled = it },
                )
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable(enabled = preferences.reminderEnabled) { showTimePicker = true }
                        .padding(horizontal = 14.dp, vertical = 12.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        "Remind me at",
                        style = MaterialTheme.typography.bodyLarge,
                        modifier = Modifier.weight(1f),
                    )
                    Text(
                        formatTime(preferences.reminderTime),
                        style = MaterialTheme.typography.bodyMedium,
                        color = if (preferences.reminderEnabled) {
                            MaterialTheme.colorScheme.onSurfaceVariant
                        } else {
                            MaterialTheme.colorScheme.outline
                        },
                    )
                }
                SwitchRow(
                    title = "New videos",
                    subtitle = null,
                    checked = preferences.newWafflesEnabled,
                    onCheckedChange = { preferences.newWafflesEnabled = it },
                )
            }

            SectionHeader("Watching")
            SettingsGroup {
                SwitchRow(
                    title = "Pause while I type",
                    subtitle = "While you write a note on a video",
                    checked = preferences.pauseWhileTyping,
                    onCheckedChange = { preferences.pauseWhileTyping = it },
                )
            }

            if (store != null && !store.isDemoMode && store.viewerDID.isNotBlank()) {
                KeyringSection(store)
            }

            if (BuildConfig.DEBUG) {
                // A developer screen, so it is not in a release build's Settings
                // at all: the encrypted-media spike's measuring rig.
                SectionHeader("Developer")
                SettingsGroup {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable(onClick = onOpenEncryptedPlaybackTest)
                            .padding(horizontal = 14.dp, vertical = 14.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Column(Modifier.weight(1f)) {
                            Text("Encrypted playback test", style = MaterialTheme.typography.bodyLarge)
                            Text(
                                "Plays the bundled encrypted demo and times its seeks",
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant,
                            )
                        }
                        Icon(Icons.AutoMirrored.Filled.KeyboardArrowRight, contentDescription = null)
                    }
                }
            }

            SectionHeader("Account")
            SettingsGroup {
                Row(
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(horizontal = 14.dp, vertical = 14.dp),
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text("Signed in", style = MaterialTheme.typography.bodyLarge)
                    Text(
                        providerHost ?: "Your provider",
                        style = MaterialTheme.typography.bodyMedium,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        modifier = Modifier
                            .weight(1f)
                            .padding(start = 12.dp),
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                Text(
                    "Sign out",
                    style = MaterialTheme.typography.bodyLarge,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier
                        .fillMaxWidth()
                        .clickable(enabled = !busy, onClick = onSignOut)
                        .padding(horizontal = 14.dp, vertical = 14.dp),
                )
            }
            if (busy) {
                LinearProgressIndicator(
                    Modifier
                        .fillMaxWidth()
                        .padding(top = 12.dp),
                )
            }
            notice?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(top = 12.dp),
                )
            }
        }
    }

    if (showTimePicker) {
        ReminderTimeDialog(
            preferences = preferences,
            onDismiss = { showTimePicker = false },
        )
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ReminderTimeDialog(preferences: Preferences, onDismiss: () -> Unit) {
    val state = rememberTimePickerState(
        initialHour = preferences.reminderTime.hour,
        initialMinute = preferences.reminderTime.minute,
    )
    TimePickerDialog(
        onDismissRequest = onDismiss,
        confirmButton = {
            TextButton(
                onClick = {
                    preferences.reminderMinutes = state.hour * 60 + state.minute
                    onDismiss()
                },
            ) { Text("Done") }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text("Cancel") }
        },
        title = { Text("Remind me at") },
    ) {
        TimePicker(state = state)
    }
}

@Composable
private fun KeyringSection(store: WaffleStore) {
    val scope = rememberCoroutineScope()
    val clipboard = LocalClipboardManager.current
    var recoveryInput by remember { mutableStateOf("") }
    var passphraseInput by remember { mutableStateOf("") }
    var revealedKey by remember { mutableStateOf<String?>(null) }
    var busy by remember { mutableStateOf(false) }
    var actionError by remember { mutableStateOf<String?>(null) }
    var actionStatus by remember { mutableStateOf<String?>(null) }

    SectionHeader("Encryption keys")
    SettingsGroup {
        Column(
            modifier = Modifier.padding(14.dp),
            verticalArrangement = Arrangement.spacedBy(8.dp),
        ) {
            when (store.keyringStatus) {
                KeyringStatus.Loading -> Text(
                    "Checking your account keys…",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                KeyringStatus.Ready -> {
                    if (revealedKey == null) {
                        Text(
                            "Your account keys are ready and backed up on your PDS. Save your recovery key somewhere outside this device so you can unlock videos on a new device.",
                            style = MaterialTheme.typography.bodySmall,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                        TextButton(onClick = {
                            scope.launch {
                                store.recoveryKeyText().onSuccess { revealedKey = it }
                                    .onFailure { actionError = it.message ?: "Could not read the recovery key." }
                            }
                        }) { Text("Show recovery key") }
                    } else {
                        val key = revealedKey.orEmpty()
                        Text(
                            "Recovery key",
                            style = MaterialTheme.typography.labelLarge,
                            color = MaterialTheme.colorScheme.primary,
                        )
                        Text(key, style = MaterialTheme.typography.bodyMedium)
                        Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                            TextButton(onClick = {
                                clipboard.setText(AnnotatedString(key))
                                actionStatus = "Recovery key copied."
                            }) { Text("Copy") }
                            TextButton(onClick = { revealedKey = null }) { Text("Hide") }
                        }
                    }
                }
                KeyringStatus.RecoveryRequired,
                KeyringStatus.Failed,
                -> {
                    val needsRecovery = store.keyringStatus == KeyringStatus.RecoveryRequired
                    Text(
                        if (needsRecovery) {
                            "This account already has encrypted history. Enter its recovery key or passphrase to unlock videos on this device."
                        } else {
                            "Sippy could not check your account keys and will not replace them automatically."
                        },
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                    if (!needsRecovery) {
                        TextButton(enabled = !busy, onClick = {
                            actionError = null
                            store.retryKeyringSetup()
                        }) { Text("Retry key check") }
                    }
                    OutlinedTextField(
                        value = recoveryInput,
                        onValueChange = { recoveryInput = it },
                        label = { Text("Recovery key") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    TextButton(
                        enabled = !busy && recoveryInput.isNotBlank(),
                        onClick = {
                            busy = true
                            actionError = null
                            actionStatus = null
                            scope.launch {
                                val result = store.recoverKeyringWithRecoveryKey(recoveryInput)
                                busy = false
                                result.onSuccess {
                                    recoveryInput = ""
                                    actionStatus = "Your account keys are restored."
                                }.onFailure { err ->
                                    actionError = err.message ?: "Could not restore your account keys."
                                }
                            }
                        },
                    ) { Text("Recover with recovery key") }
                    OutlinedTextField(
                        value = passphraseInput,
                        onValueChange = { passphraseInput = it },
                        label = { Text("Recovery passphrase") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    TextButton(
                        enabled = !busy && passphraseInput.isNotBlank(),
                        onClick = {
                            busy = true
                            actionError = null
                            actionStatus = null
                            scope.launch {
                                val result = store.recoverKeyringWithPassphrase(passphraseInput)
                                busy = false
                                result.onSuccess {
                                    passphraseInput = ""
                                    actionStatus = "Your account keys are restored."
                                }.onFailure { err ->
                                    actionError = err.message ?: "Could not restore your account keys."
                                }
                            }
                        },
                    ) { Text("Recover with passphrase") }
                }
            }
            store.keyringError?.let { err ->
                if (store.keyringStatus != KeyringStatus.Ready || actionError == null) {
                    Text(
                        err,
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.error,
                    )
                }
            }
            actionStatus?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.primary,
                )
            }
            actionError?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                )
            }
        }
    }
}

@Composable
private fun SectionHeader(title: String) {
    Text(
        title,
        style = MaterialTheme.typography.labelLarge,
        color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(start = 14.dp, top = 20.dp, bottom = 6.dp),
    )
}

// SettingsItem is the Material 3 grouped list: one tonal block per section.
@Composable
private fun SettingsGroup(content: @Composable ColumnScope.() -> Unit) {
    Surface(
        shape = RoundedCornerShape(22.dp),
        color = MaterialTheme.colorScheme.surfaceContainer,
        modifier = Modifier.fillMaxWidth(),
    ) {
        Column(modifier = Modifier.clip(RoundedCornerShape(22.dp)), content = content)
    }
}

@Composable
private fun SwitchRow(
    title: String,
    subtitle: String?,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable { onCheckedChange(!checked) }
            .heightIn(min = 56.dp)
            .padding(horizontal = 14.dp, vertical = 8.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(Modifier.weight(1f)) {
            Text(title, style = MaterialTheme.typography.bodyLarge)
            if (subtitle != null) {
                Text(
                    subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        Switch(checked = checked, onCheckedChange = onCheckedChange)
    }
}

/// "London" out of "Europe/London", for the line under a name.
fun zoneLabel(id: String): String = id.substringAfterLast('/').replace('_', ' ')
