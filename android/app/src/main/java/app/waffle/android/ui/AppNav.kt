package app.waffle.android.ui

import android.net.Uri
import androidx.camera.lifecycle.ProcessCameraProvider
import androidx.compose.animation.AnimatedContentTransitionScope
import androidx.compose.animation.EnterTransition
import androidx.compose.animation.ExitTransition
import androidx.compose.animation.core.CubicBezierEasing
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.slideInHorizontally
import androidx.compose.animation.slideOutHorizontally
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.navigation.NavGraph.Companion.findStartDestination
import androidx.navigation.NavBackStackEntry
import androidx.navigation.NavHostController
import androidx.navigation.NavType
import androidx.navigation.compose.NavHost
import androidx.navigation.compose.composable
import androidx.navigation.compose.rememberNavController
import androidx.navigation.navArgument
import app.waffle.android.BuildConfig
import app.waffle.android.auth.SessionRecord
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.ui.components.FriendsIcon
import app.waffle.android.ui.components.TodayIcon
import app.waffle.android.ui.components.prefetchVideoFrames
import app.waffle.android.ui.friends.ConversationScreen
import app.waffle.android.ui.theme.SippyTheme
import app.waffle.android.ui.friends.FriendsScreen
import app.waffle.android.ui.friends.InviteSheet
import app.waffle.android.ui.media.PlayerScreen
import app.waffle.android.ui.media.RecordScreen
import app.waffle.android.ui.media.warmRecorder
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

    // Conversation IDs are at:// space URIs with slashes, so a path argument
    // has to be encoded to stay one navigation segment.
    fun conversation(id: String): String = "conversation/${Uri.encode(id)}"

    fun record(id: String): String = "record/${Uri.encode(id)}"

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

    NavHost(
        navController = navController,
        startDestination = Routes.Welcome,
        enterTransition = { enter(pop = false) },
        exitTransition = { exit(pop = false) },
        popEnterTransition = { enter(pop = true) },
        popExitTransition = { exit(pop = true) },
    ) {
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
    session: SessionRecord? = null,
    pdsUrl: String?,
    busy: Boolean,
    notice: String?,
    onSignOut: () -> Unit,
    onReauthRequired: (String, String) -> Unit = { _, _ -> },
) {
    val navController = rememberNavController()
    var showInvite by rememberSaveable { mutableStateOf(false) }

    NavHost(
        navController = navController,
        startDestination = Routes.Today,
        enterTransition = { enter(pop = false) },
        exitTransition = { exit(pop = false) },
        popEnterTransition = { enter(pop = true) },
        popExitTransition = { exit(pop = true) },
    ) {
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
                conversationID = Uri.decode(entry.arguments?.getString(ID_ARG).orEmpty()),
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
                store = store,
            )
        }
        composable(Routes.Profile) {
            ProfileScreen(
                preferences = preferences,
                session = session,
                isDemoMode = store.isDemoMode,
                onReauthRequired = onReauthRequired,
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
                    val replace: (List<String>) -> Unit = { unseen ->
                        navController.navigate(Routes.player(unseen)) {
                            popUpTo(Routes.Player) { inclusive = true }
                        }
                    }
                    val known = store.unseenNow(conversation.id)
                    if (known != null) {
                        replace(known.map { it.id })
                    } else {
                        scope.launch { replace(store.unseen(conversation.id).map { it.id }) }
                    }
                },
            )
        }
        composable(
            route = Routes.Record,
            arguments = listOf(navArgument(ID_ARG) { type = NavType.StringType }),
        ) { entry ->
            val conversation = store.conversation(
                Uri.decode(entry.arguments?.getString(ID_ARG).orEmpty()),
            )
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

    // Friends shows each conversation's latest still; fetching them while Today
    // is up means switching tabs never waits for a decode.
    val context = LocalContext.current
    LaunchedEffect(store.conversations) {
        prefetchVideoFrames(
            context,
            store.conversations.mapNotNull { it.latest?.localPath?.takeIf(String::isNotBlank) },
        )
    }
    // The camera service takes a moment to connect the first time, and Record
    // is the app's main action: connecting while Today is up makes the first
    // Record open straight into a live preview. It only connects; nothing is
    // opened or bound until Record asks, and only once Today has drawn.
    LaunchedEffect(Unit) {
        withFrameNanos {}
        ProcessCameraProvider.getInstance(context.applicationContext)
        warmRecorder()
    }

    if (showInvite) {
        InviteSheet(
            onDismiss = { showInvite = false },
            onStartDirect = store.conversationInvites::startDirect,
            onAcceptInvitation = store.conversationInvites::acceptInvitation,
            onOpenConversation = { conversationId ->
                showInvite = false
                navController.navigate(Routes.conversation(conversationId))
            },
        )
    }
}

// Motion is quick and never in the way. Navigation's default is a 700 ms
// crossfade, which makes every tap feel like a wait; here a page slides a short
// way along the X axis while it fades (Material's shared axis) in about a third
// of that, the two tabs crossfade in place, and the black media screens fade in
// over the page they were opened from rather than sliding a picture sideways.
private const val PAGE_MS = 240
private const val PAGE_FADE_OUT_MS = 90
private const val TAB_MS = 150
private const val MEDIA_MS = 180

// Material's emphasized decelerate: the page arrives fast and settles.
private val Emphasized = CubicBezierEasing(0.05f, 0.7f, 0.1f, 1f)

private val tabRoutes = setOf(Routes.Today, Routes.Friends)
private val mediaRoutes = setOf(Routes.Player, Routes.Record)

private fun AnimatedContentTransitionScope<NavBackStackEntry>.enter(pop: Boolean): EnterTransition {
    val from = initialState.destination.route
    val to = targetState.destination.route
    return when {
        to in mediaRoutes || from in mediaRoutes -> fadeIn(tween(MEDIA_MS))
        from in tabRoutes && to in tabRoutes -> fadeIn(tween(TAB_MS))
        else -> slideInHorizontally(tween(PAGE_MS, easing = Emphasized)) { width ->
            if (pop) -width / 10 else width / 10
        } + fadeIn(tween(PAGE_MS))
    }
}

private fun AnimatedContentTransitionScope<NavBackStackEntry>.exit(pop: Boolean): ExitTransition {
    val from = initialState.destination.route
    val to = targetState.destination.route
    return when {
        // The page stays put under a media screen fading in over it.
        to in mediaRoutes && from !in mediaRoutes -> ExitTransition.KeepUntilTransitionsFinished
        from in mediaRoutes -> fadeOut(tween(MEDIA_MS))
        from in tabRoutes && to in tabRoutes -> fadeOut(tween(TAB_MS))
        else -> slideOutHorizontally(tween(PAGE_MS, easing = Emphasized)) { width ->
            if (pop) width / 10 else -width / 10
        } + fadeOut(tween(PAGE_FADE_OUT_MS))
    }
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
) = SippyTheme {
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
