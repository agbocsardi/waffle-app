package app.waffle.android

import android.app.Application
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import app.waffle.android.upload.UploadQueueCoordinator
import java.io.File
import java.util.concurrent.CountDownLatch

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for a client: the device's nameservers, and (in debug builds
// only) the local AT Protocol test network.
//
// It also holds the shared Preferences, AuthRepository, KeyringStore,
// UploadQueueCoordinator and WaffleStore instances so foreground UI and
// background WorkManager transfers coordinate through one queue owner.
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val authRepository: AuthRepository by lazy { AuthRepository(this) }
    val keyringStore: KeyringStore by lazy { KeyringStore(filesDir) }
    val uploadQueueCoordinator: UploadQueueCoordinator by lazy {
        UploadQueueCoordinator(
            context = this,
            authRepository = authRepository,
            keyringStore = keyringStore,
            onPublished = { store.syncNow() },
        )
    }
    val store: WaffleStore by lazy {
        WaffleStore(
            context = this,
            preferences = preferences,
            authRepository = authRepository,
            keyringStore = keyringStore,
            uploadQueueCoordinator = uploadQueueCoordinator,
        )
    }

    private val coreSetup = CountDownLatch(1)

    /// Blocks until the dev network and DNS servers are installed. Call it off
    /// the main thread, before building an OAuth, sync, profile, or upload client.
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
            // Raw camera takes and unencrypted fMP4 staging directories left
            // over from a process killed before PrepareSend are disposable;
            // queued encrypted uploads live in each account's persistent
            // cacheDir/uploads directory and survive restarts.
            File(filesDir, "recordings").deleteRecursively()
            File(filesDir, "staging").deleteRecursively()
        }, "waffle-core-setup").start()
        getSharedPreferences(Preferences.FILE_NAME, MODE_PRIVATE)
    }
}
