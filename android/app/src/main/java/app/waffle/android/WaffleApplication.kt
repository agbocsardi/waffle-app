package app.waffle.android

import android.app.Application
import app.waffle.android.auth.AuthRepository
import app.waffle.android.auth.KeyringStore
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import java.io.File
import java.util.concurrent.CountDownLatch

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for a client: the device's nameservers, and (in debug builds
// only) the local AT Protocol test network. Both are process-wide, and the core
// reads them when it builds a client, so AuthRepository and WaffleStore wait
// for this setup (awaitCoreSetup).
//
// It also holds the shared Preferences, AuthRepository, KeyringStore and
// WaffleStore instances so foreground UI and background WorkManager transfers
// coordinate on the same session and account cache.
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val authRepository: AuthRepository by lazy { AuthRepository(this) }
    val keyringStore: KeyringStore by lazy { KeyringStore(filesDir) }
    val store: WaffleStore by lazy { WaffleStore(this, preferences, authRepository, keyringStore) }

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
            // Raw camera takes left over from a process killed before staging
            // are temporary; queued encrypted uploads live in each account's
            // persistent uploads directory and survive restarts.
            File(filesDir, "recordings").deleteRecursively()
        }, "waffle-core-setup").start()
        // SharedPreferences loads its file on a thread of its own once asked
        // for; asking now means the first screen to read a setting finds it
        // already in memory instead of waiting on the disk.
        getSharedPreferences(Preferences.FILE_NAME, MODE_PRIVATE)
    }
}
