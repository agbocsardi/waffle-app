package app.waffle.android

import android.app.Application
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.auth.SessionCoordinatorHolder
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.upload.UploadQueueCoordinator
import java.io.File
import java.util.concurrent.CountDownLatch

// WaffleApplication wires process-wide singletons so foreground UI, Profile,
// and background WorkManager all share ONE SessionCoordinator and ONE
// UploadQueueCoordinator per active account.
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val authRepository: AuthRepository by lazy { AuthRepository(this) }
    val sessionCoordinatorHolder: SessionCoordinatorHolder by lazy {
        SessionCoordinatorHolder(this, authRepository)
    }
    val keyringStore: KeyringStore by lazy { KeyringStore(filesDir) }
    val uploadQueueCoordinator: UploadQueueCoordinator by lazy {
        UploadQueueCoordinator(
            context = this,
            authRepository = authRepository,
            sessionCoordinatorHolder = sessionCoordinatorHolder,
            keyringStore = keyringStore,
            onPublished = { store.syncNow() },
        )
    }
    val store: WaffleStore by lazy {
        WaffleStore(
            context = this,
            preferences = preferences,
            authRepository = authRepository,
            sessionCoordinatorHolder = sessionCoordinatorHolder,
            keyringStore = keyringStore,
            uploadQueueCoordinator = uploadQueueCoordinator,
        )
    }

    private val coreSetup = CountDownLatch(1)

    fun awaitCoreSetup() = coreSetup.await()

    override fun onCreate() {
        super.onCreate()
        Thread({
            try {
                DevNetwork.install()
                DnsServers.install(this)
            } finally {
                coreSetup.countDown()
            }
            File(filesDir, "recordings").deleteRecursively()
            File(filesDir, "staging").deleteRecursively()
        }, "waffle-core-setup").start()
        getSharedPreferences(Preferences.FILE_NAME, MODE_PRIVATE)
    }
}
