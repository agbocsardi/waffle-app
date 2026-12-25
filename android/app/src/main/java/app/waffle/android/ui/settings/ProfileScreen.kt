package app.waffle.android.ui.settings

import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.PickVisualMediaRequest
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Search
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.LinearProgressIndicator
import androidx.compose.material3.ListItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Surface
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardCapitalization
import androidx.compose.ui.unit.dp
import app.waffle.android.auth.SessionRecord
import app.waffle.android.data.AvatarChange
import app.waffle.android.data.Preferences
import app.waffle.android.data.ProfileData
import app.waffle.android.data.ProfileRepository
import app.waffle.android.data.formatTime
import app.waffle.android.ui.components.Avatar
import app.waffle.android.ui.components.WafflePrimaryButton
import app.waffle.android.ui.components.WaffleSecondaryButton
import app.waffle.core.mobile.Mobile
import java.io.File
import java.time.LocalTime
import java.time.ZoneId
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

@Composable
fun ProfileScreen(
    preferences: Preferences,
    session: SessionRecord? = null,
    isDemoMode: Boolean = false,
    onReauthRequired: (String, String) -> Unit = { _, _ -> },
    onBack: () -> Unit,
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val repository = remember(context) { ProfileRepository(context.applicationContext) }
    val liveSession = session?.takeIf { !isDemoMode }

    var showTimeZones by remember { mutableStateOf(false) }
    var displayName by remember(liveSession?.did) { mutableStateOf(preferences.displayName) }
    var remoteAvatarCid by remember(liveSession?.did) { mutableStateOf("") }
    var profileLoaded by remember(liveSession?.did) { mutableStateOf(liveSession == null) }
    var avatarRemoved by remember(liveSession?.did) { mutableStateOf(false) }
    var localAvatarReplaced by remember(liveSession?.did) { mutableStateOf(false) }
    var blueskyImported by remember(liveSession?.did) { mutableStateOf(false) }
    var loading by remember(liveSession?.did) { mutableStateOf(false) }
    var saving by remember { mutableStateOf(false) }
    var statusMessage by remember { mutableStateOf<String?>(null) }
    var errorMessage by remember { mutableStateOf<String?>(null) }
    var blueskyPreview by remember(liveSession?.did) { mutableStateOf<ProfileData?>(null) }

    LaunchedEffect(liveSession?.did) {
        val active = liveSession ?: return@LaunchedEffect
        loading = true
        profileLoaded = false
        errorMessage = null
        repository.fetchProfile(active.did).onSuccess { fetched ->
            profileLoaded = true
            if (fetched.handle.isNotBlank()) {
                preferences.handle = fetched.handle
            }
            if (fetched.fromBluesky) {
                blueskyPreview = fetched
            } else {
                blueskyPreview = null
                remoteAvatarCid = fetched.avatarCid
                if (fetched.displayName.isNotBlank()) {
                    displayName = fetched.displayName
                    preferences.displayName = fetched.displayName
                }
                if (fetched.timeZone.isNotBlank() && !preferences.autoTimeZone) {
                    preferences.timeZoneId = fetched.timeZone
                }
                val localMatches = fetched.avatarCid.isNotBlank() &&
                    preferences.photoPath?.let { path ->
                        val f = File(path)
                        f.isFile && f.name.startsWith("avatar-${fetched.avatarCid}.")
                    } == true
                if (fetched.avatarCid.isNotBlank() && !localMatches && !avatarRemoved) {
                    repository.cacheRemoteAvatar(active.pdsUrl, active.did, fetched.avatarCid)
                        .onSuccess { cached -> preferences.photoPath = cached.absolutePath }
                }
            }
        }.onFailure { err ->
            var fallbackSucceeded = false
            if (!preferences.blueskyImportDismissed) {
                repository.previewBlueskyImport(active.did).onSuccess { preview ->
                    if (preview.handle.isNotBlank()) preferences.handle = preview.handle
                    blueskyPreview = preview
                    fallbackSucceeded = true
                }
            }
            // Only show an error if fallback preview also did not succeed.
            errorMessage = if (fallbackSucceeded) {
                null
            } else {
                err.message ?: "Could not load your profile."
            }
        }
        loading = false
    }

    Column(Modifier.fillMaxSize()) {
        TopAppBar(
            title = { Text("Profile") },
            navigationIcon = {
                IconButton(onClick = onBack) {
                    Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Settings")
                }
            },
        )
        if (loading || saving) {
            LinearProgressIndicator(Modifier.fillMaxWidth())
        }
        Column(
            modifier = Modifier
                .fillMaxSize()
                .verticalScroll(rememberScrollState())
                .navigationBarsPadding()
                .padding(horizontal = 16.dp)
                .padding(bottom = 28.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp),
        ) {
            val preview = blueskyPreview
            if (preview != null && !preferences.blueskyImportDismissed) {
                BlueskyImportCard(
                    preview = preview,
                    onUse = {
                        if (preview.displayName.isNotBlank()) {
                            displayName = preview.displayName
                            preferences.displayName = preview.displayName
                        }
                        if (preview.handle.isNotBlank()) {
                            preferences.handle = preview.handle
                        }
                        preferences.blueskyImportDismissed = true
                        blueskyPreview = null
                        blueskyImported = true
                        statusMessage = "Imported from Bluesky. Save to publish your Sippy profile."
                    },
                    onDismiss = {
                        preferences.blueskyImportDismissed = true
                        blueskyPreview = null
                    },
                )
            }
            PhotoBlock(
                preferences = preferences,
                displayName = displayName,
                avatarRemoved = avatarRemoved,
                hasAvatar = !avatarRemoved && (preferences.photoPath != null || remoteAvatarCid.isNotBlank()),
                onPhotoPicked = {
                    avatarRemoved = false
                    localAvatarReplaced = true
                    statusMessage = null
                    errorMessage = null
                },
                onRemovePhoto = {
                    avatarRemoved = true
                    localAvatarReplaced = false
                    if (liveSession == null) {
                        preferences.photoPath = null
                    }
                    statusMessage = null
                    errorMessage = null
                },
            )
            OutlinedTextField(
                value = displayName,
                onValueChange = {
                    displayName = it
                    statusMessage = null
                    errorMessage = null
                    if (liveSession == null) {
                        preferences.displayName = it
                    }
                },
                label = { Text("Display name") },
                singleLine = true,
                keyboardOptions = KeyboardOptions(
                    capitalization = KeyboardCapitalization.Words,
                    imeAction = ImeAction.Done,
                ),
                modifier = Modifier.fillMaxWidth(),
            )
            val handleLabel = preferences.handle.ifBlank { liveSession?.did.orEmpty() }
            if (handleLabel.isNotBlank()) {
                Text(
                    if (handleLabel.startsWith("did:")) handleLabel else "@$handleLabel",
                    style = MaterialTheme.typography.bodyMedium,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                    modifier = Modifier.padding(start = 4.dp),
                )
            }

            Text(
                "Time zone",
                style = MaterialTheme.typography.labelLarge,
                color = MaterialTheme.colorScheme.primary,
                modifier = Modifier.padding(start = 4.dp, top = 10.dp),
            )
            Surface(
                shape = RoundedCornerShape(22.dp),
                color = MaterialTheme.colorScheme.surfaceContainer,
                modifier = Modifier.fillMaxWidth(),
            ) {
                Column {
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { preferences.autoTimeZone = !preferences.autoTimeZone }
                            .padding(horizontal = 14.dp, vertical = 10.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            "Set automatically",
                            style = MaterialTheme.typography.bodyLarge,
                            modifier = Modifier.weight(1f),
                        )
                        Switch(
                            checked = preferences.autoTimeZone,
                            onCheckedChange = { preferences.autoTimeZone = it },
                        )
                    }
                    Row(
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable(enabled = !preferences.autoTimeZone) { showTimeZones = true }
                            .padding(horizontal = 14.dp, vertical = 14.dp),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        Text(
                            zoneLabel(preferences.timeZone.id),
                            style = MaterialTheme.typography.bodyLarge,
                            color = if (preferences.autoTimeZone) {
                                MaterialTheme.colorScheme.onSurfaceVariant
                            } else {
                                MaterialTheme.colorScheme.onSurface
                            },
                            modifier = Modifier.weight(1f),
                        )
                        Text(
                            formatTime(LocalTime.now(preferences.timeZone)),
                            style = MaterialTheme.typography.bodyMedium,
                            color = MaterialTheme.colorScheme.onSurfaceVariant,
                        )
                    }
                }
            }
            Text(
                "Friends see your local time next to your waffles.",
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(horizontal = 4.dp),
            )

            if (liveSession != null) {
                WafflePrimaryButton(
                    onClick = {
                        if (saving) return@WafflePrimaryButton
                        saving = true
                        statusMessage = null
                        errorMessage = null
                        val nameToSave = displayName.trim()
                        val tzToSave = preferences.timeZone.id
                        val change = when {
                            avatarRemoved -> AvatarChange.Remove
                            localAvatarReplaced && !preferences.photoPath.isNullOrBlank() ->
                                AvatarChange.Replace(preferences.photoPath!!)
                            else -> {
                                val localMatches = remoteAvatarCid.isNotBlank() &&
                                    preferences.photoPath?.let { path ->
                                        val f = File(path)
                                        f.isFile && f.name.startsWith("avatar-$remoteAvatarCid.")
                                    } == true
                                AvatarChange.KeepExisting(
                                    remoteAvatarCid = remoteAvatarCid,
                                    localPhotoPath = preferences.photoPath,
                                    localMatchesRemoteCid = localMatches,
                                )
                            }
                        }
                        scope.launch {
                            val result = repository.saveProfile(
                                session = liveSession,
                                displayName = nameToSave,
                                timeZone = tzToSave,
                                avatarChange = change,
                            )
                            saving = false
                            result.onSuccess { saved ->
                                preferences.displayName = saved.displayName
                                displayName = saved.displayName
                                remoteAvatarCid = saved.avatarCid
                                if (avatarRemoved) {
                                    preferences.photoPath = null
                                    avatarRemoved = false
                                }
                                localAvatarReplaced = false
                                if (saved.timeZone.isNotBlank() && !preferences.autoTimeZone) {
                                    preferences.timeZoneId = saved.timeZone
                                }
                                statusMessage = "Profile saved."
                            }.onFailure { err ->
                                val ex = err as? Exception
                                if (ex != null && Mobile.isReauthRequired(ex)) {
                                    onReauthRequired(liveSession.did, liveSession.keyAlias)
                                } else {
                                    errorMessage = err.message ?: "Could not save your profile."
                                }
                            }
                        }
                    },
                    enabled = profileSaveEnabled(
                        profileLoaded = profileLoaded,
                        avatarRemoved = avatarRemoved,
                        localAvatarReplaced = localAvatarReplaced,
                        blueskyImported = blueskyImported,
                        displayName = displayName,
                        loading = loading,
                        saving = saving,
                    ),
                    modifier = Modifier
                        .fillMaxWidth()
                        .padding(top = 8.dp),
                ) {
                    Text(if (saving) "Saving…" else "Save profile")
                }
            }

            statusMessage?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.primary,
                    modifier = Modifier.padding(horizontal = 4.dp),
                )
            }
            errorMessage?.let {
                Text(
                    it,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.error,
                    modifier = Modifier.padding(horizontal = 4.dp),
                )
            }
        }
    }

    if (showTimeZones) {
        TimeZoneSheet(
            current = preferences.timeZoneId,
            onPick = {
                preferences.timeZoneId = it
                showTimeZones = false
            },
            onDismiss = { showTimeZones = false },
        )
    }
}

internal fun profileSaveEnabled(
    profileLoaded: Boolean,
    avatarRemoved: Boolean,
    localAvatarReplaced: Boolean,
    blueskyImported: Boolean,
    displayName: String,
    loading: Boolean,
    saving: Boolean,
): Boolean = !saving && !loading && displayName.isNotBlank() &&
    (profileLoaded || avatarRemoved || localAvatarReplaced || blueskyImported)

@Composable
private fun BlueskyImportCard(
    preview: ProfileData,
    onUse: () -> Unit,
    onDismiss: () -> Unit,
) {
    val summary = listOfNotNull(
        preview.displayName.takeIf { it.isNotBlank() },
        preview.handle.takeIf { it.isNotBlank() }?.let { "@$it" },
    ).joinToString(" · ").ifBlank { "Your Bluesky name and handle" }
    Surface(
        shape = RoundedCornerShape(16.dp),
        color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = 4.dp),
    ) {
        Column(Modifier.padding(14.dp)) {
            Text("Use your Bluesky profile?", style = MaterialTheme.typography.titleSmall)
            Text(
                summary,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
            )
            Row(
                modifier = Modifier.padding(top = 10.dp),
                horizontalArrangement = Arrangement.spacedBy(8.dp),
            ) {
                WafflePrimaryButton(onClick = onUse, modifier = Modifier.weight(1f)) {
                    Text("Use it")
                }
                WaffleSecondaryButton(onClick = onDismiss, modifier = Modifier.weight(1f)) {
                    Text("Not now")
                }
            }
        }
    }
}

@Composable
private fun PhotoBlock(
    preferences: Preferences,
    displayName: String,
    avatarRemoved: Boolean,
    hasAvatar: Boolean,
    onPhotoPicked: () -> Unit,
    onRemovePhoto: () -> Unit,
) {
    val scope = rememberCoroutineScope()
    val picker = rememberLauncherForActivityResult(ActivityResultContracts.PickVisualMedia()) { uri ->
        if (uri != null) {
            scope.launch {
                val ok = withContext(Dispatchers.IO) { preferences.importPhoto(uri) }
                if (ok) onPhotoPicked()
            }
        }
    }
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(top = 8.dp),
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Avatar(
            name = displayName.ifBlank { preferences.handle.ifBlank { "?" } },
            photoPath = if (avatarRemoved) null else preferences.photoPath,
            size = 78.dp,
        )
        Row(
            horizontalArrangement = Arrangement.spacedBy(8.dp),
            verticalAlignment = Alignment.CenterVertically,
            modifier = Modifier.padding(bottom = 4.dp),
        ) {
            TextButton(
                onClick = {
                    picker.launch(
                        PickVisualMediaRequest(ActivityResultContracts.PickVisualMedia.ImageOnly),
                    )
                },
            ) {
                Text("Change photo")
            }
            if (hasAvatar) {
                TextButton(onClick = onRemovePhoto) {
                    Text("Remove photo")
                }
            }
        }
    }
}

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun TimeZoneSheet(current: String, onPick: (String) -> Unit, onDismiss: () -> Unit) {
    var query by rememberSaveable { mutableStateOf("") }
    val all = remember { ZoneId.getAvailableZoneIds().sorted() }
    val zones = remember(query) {
        if (query.isBlank()) all else all.filter { it.contains(query, ignoreCase = true) }
    }
    ModalBottomSheet(onDismissRequest = onDismiss) {
        Column(
            modifier = Modifier
                .fillMaxWidth()
                .fillMaxHeight(0.92f)
                .padding(horizontal = 16.dp),
        ) {
            Text("Time zone", style = MaterialTheme.typography.headlineSmall)
            OutlinedTextField(
                value = query,
                onValueChange = { query = it },
                singleLine = true,
                leadingIcon = { Icon(Icons.Filled.Search, contentDescription = null) },
                placeholder = { Text("Search time zones") },
                modifier = Modifier
                    .fillMaxWidth()
                    .padding(top = 8.dp),
            )
            LazyColumn(Modifier.weight(1f)) {
                items(zones, key = { it }) { zone ->
                    ListItem(
                        onClick = { onPick(zone) },
                        trailingContent = if (zone == current) {
                            { Icon(Icons.Filled.Check, contentDescription = "Selected") }
                        } else {
                            null
                        },
                        content = { Text(zone) },
                    )
                }
            }
        }
    }
}
