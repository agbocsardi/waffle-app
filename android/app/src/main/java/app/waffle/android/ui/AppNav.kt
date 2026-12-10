package app.waffle.android.ui

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.NavHostController
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import androidx.navigation.navArgument
import app.waffle.android.BuildConfig
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.ui.components.FriendsIcon
import app.waffle.android.ui.components.TodayIcon
import app.waffle.android.ui.friends.ConversationScreen
import app.waffle.android.ui.friends.FriendsScreen
import app.waffle.android.ui.friends.InviteSheet
import app.waffle.android.ui.media.PlayerScreen
import app.waffle.android.ui.media.RecordScreen
import app.waffle.android.ui.media.spike.EncryptedPlaybackScreen
import app.waffle.android.ui.onboarding.AccountsExplainerSheet
import app.waffle.android.ui.onboarding.CreateAccountScreen
import app.waffle.android.ui.onboarding.SignInScreen
import app.waffle.android.ui.onboarding.WelcomeScreen
import app.waffle.android.ui.settings.ProfileScreen
import app.waffle.android.ui.settings.SettingsScreen
import app.waffle.android.ui.today.TodayScreen
import kotlinx.coroutines.launch

// Every route in one place so a deep link, a notification and a button all name
// the same screen.
object Routes {
    const val Welcome = "welcome"
    const val SignIn = "signIn"
    const val CreateAccount = "createAccount"

    const val Today = "today"
    const val Friends = "friends"
    const val Conversation = "conversation/{id}"
    const val Settings = "settings"
    const val Profile = "profile"
    const val Player = "player?ids={ids}"
    const val Record = "record/{id}"
    // The encrypted-media spike's measuring screen, reachable from Settings'
    // Developer section in a debug build only.
    const val EncryptedPlaybackTest = "developer/encryptedPlayback"

    fun conversation(id: String): String = "conversation/$id"

    fun record(id: String): String = "record/$id"

    // The player opens either a set of waffles (a round's unseen ones) or, from
    // a conversation, a single one.
    fun player(ids: List<String>): String = "player?ids=" + ids.joinToString(",")
}

private const val ID_ARG = "id"
private const val IDS_ARG = "ids"

@Composable
fun SignedOutNav(
    busy: Boolean,
    notice: String?,
    onSignIn: (String) -> Unit,
    onOpenUrl: (String) -> Unit,
) {
    val navController = rememberNavController()
    var showExplainer by rememberSaveable { mutableStateOf(false) }

    NavHost(navController = navController, startDestination = Routes.Welcome) {
        composable(Routes.Welcome) {
            WelcomeScreen(
                onSignIn = { navController.navigate(Routes.SignIn) },
                onCreateAccount = { navController.navigate(Routes.CreateAccount) },
                onHowAccountsWork = { showExplainer = true },
            )
        }
        composable(Routes.SignIn) {
            SignInScreen(
                busy = busy,
                notice = notice,
                onSignIn = onSignIn,
                onBack = { navController.popBackStack() },
                onHowAccountsWork = { showExplainer = true },
            )
        }
        composable(Routes.CreateAccount) {
            CreateAccountScreen(
                onOpenProvider = onOpenUrl,
                onSignIn = {
                    navController.navigate(Routes.SignIn) {
                        // Signing in from here goes straight back to the one
                        // sign-in screen instead of stacking a second one.
                        popUpTo(Routes.Welcome)
                    }
                },
                onBack = { navController.popBackStack() },
                onHowAccountsWork = { showExplainer = true },
            )
        }
    }

    if (showExplainer) AccountsExplainerSheet(onDismiss = { showExplainer = false })
}

@Composable
fun SignedInNav(
    store: WaffleStore,
    preferences: Preferences,
    pdsUrl: String?,
    busy: Boolean,
    notice: String?,
    onSignOut: () -> Unit,
) {
    val navController = rememberNavController()
    var showInvite by rememberSaveable { mutableStateOf(false) }

    NavHost(navController = navController, startDestination = Routes.Today) {
        composable(Routes.Today) {
            MainShell(navController, Tab.Today) { padding ->
                Box(Modifier.padding(padding)) {
                    TodayScreen(
                        store = store,
                        onOpenSettings = { navController.navigate(Routes.Settings) },
                        onPlay = { navController.navigate(Routes.player(it)) },
                        onRecord = { navController.navigate(Routes.record(it.id)) },
                        onOpenConversation = { navController.navigate(Routes.conversation(it.id)) },
                    )
                }
            }
        }
        composable(Routes.Friends) {
            MainShell(navController, Tab.Friends) { padding ->
                Box(Modifier.padding(padding)) {
                    FriendsScreen(
                        store = store,
                        onOpenConversation = { navController.navigate(Routes.conversation(it.id)) },
                        onInvite = { showInvite = true },
                    )
                }
            }
        }
        composable(
            route = Routes.Conversation,
            arguments = listOf(navArgument(ID_ARG) { type = NavType.StringType }),
        ) { entry ->
            ConversationScreen(
                store = store,
                conversationID = entry.arguments?.getString(ID_ARG).orEmpty(),
                onBack = { navController.popBackStack() },
                onPlay = { navController.navigate(Routes.player(it)) },
                onRecord = { navController.navigate(Routes.record(it.id)) },
            )
        }
        composable(Routes.Settings) {
            SettingsScreen(
                preferences = preferences,
                me = store.me,
                pdsUrl = pdsUrl,
                busy = busy,
                notice = notice,
                onOpenProfile = { navController.navigate(Routes.Profile) },
                onOpenEncryptedPlaybackTest = {
                    navController.navigate(Routes.EncryptedPlaybackTest)
                },
                onSignOut = onSignOut,
                onBack = { navController.popBackStack() },
            )
        }
        composable(Routes.Profile) {
            ProfileScreen(
                preferences = preferences,
                onBack = { navController.popBackStack() },
            )
        }
        if (BuildConfig.DEBUG) {
            composable(Routes.EncryptedPlaybackTest) {
                EncryptedPlaybackScreen(onClose = { navController.popBackStack() })
            }
        }
        composable(
            route = Routes.Player,
            arguments = listOf(navArgument(IDS_ARG) { type = NavType.StringType; defaultValue = "" }),
        ) { entry ->
            val scope = rememberCoroutineScope()
            val ids = entry.arguments
                ?.getString(IDS_ARG)
                .orEmpty()
                .split(',')
                .filter { it.isNotBlank() }
                // A player opened without a playlist plays what is new, which is
                // Today's state the core filled.
                val playlist = ids.ifEmpty { store.today?.new?.map { it.id }.orEmpty() }
            PlayerScreen(
                ids = playlist,
                store = store,
                pauseWhileTyping = preferences.pauseWhileTyping,
                onClose = { navController.popBackStack() },
                onRecord = { conversation ->
                    navController.navigate(Routes.record(conversation.id)) {
                        popUpTo(Routes.Today)
                    }
                },
                onPlayConversation = { conversation ->
                    // Replacing the player keeps one exit from a run of waffles
                    // to the next: the sheet is a door, not a stack.
                    scope.launch {
                        val unseen = store.unseen(conversation.id).map { it.id }
                        navController.navigate(Routes.player(unseen)) {
                            popUpTo(Routes.Player) { inclusive = true }
                        }
                    }
                },
            )
        }
        composable(
            route = Routes.Record,
            arguments = listOf(navArgument(ID_ARG) { type = NavType.StringType }),
        ) { entry ->
            val conversation = store.conversation(entry.arguments?.getString(ID_ARG).orEmpty())
            if (conversation != null) {
                RecordScreen(
                    conversation = conversation,
                    store = store,
                    onClose = { navController.popBackStack() },
                    onSent = {
                        // However Record was reached, sending ends at Today,
                        // where the conversation has just left Your turn.
                        navController.navigate(Routes.Today) {
                            popUpTo(Routes.Today)
                            launchSingleTop = true
                        }
                    },
                )
            }
        }
    }

    if (showInvite) InviteSheet(onDismiss = { showInvite = false })
}

private enum class Tab(val route: String, val label: String, val icon: ImageVector) {
    Today(Routes.Today, "Today", TodayIcon),
    Friends(Routes.Friends, "Friends", FriendsIcon),
}

// MainShell is the two-tab frame. Today and Friends are siblings, so switching
// tabs keeps each one's state without stacking copies of them.
@Composable
private fun MainShell(
    navController: NavHostController,
    selected: Tab,
    content: @Composable (PaddingValues) -> Unit,
) {
    Scaffold(
        bottomBar = {
            NavigationBar {
                Tab.entries.forEach { tab ->
                    NavigationBarItem(
                        selected = tab == selected,
                        onClick = {
                            if (tab == selected) return@NavigationBarItem
                            navController.navigate(tab.route) {
                                popUpTo(navController.graph.findStartDestination().id) {
                                    saveState = true
                                }
                                launchSingleTop = true
                                restoreState = true
                            }
                        },
                        icon = { Icon(tab.icon, contentDescription = null) },
                        label = { Text(tab.label) },
                    )
                }
            }
        },
    ) { padding -> content(padding) }
}
