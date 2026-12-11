package app.waffle.android

import android.app.Application
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore
import java.io.File
import java.util.concurrent.CountDownLatch

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for an OAuth client: the device's nameservers, and (in debug
// builds only) the local AT Protocol test network. Both are process-wide, and
// the core reads them when it builds a client, so AuthRepository waits for this
// setup before its first client (awaitCoreSetup).
//
// The setup runs off the main thread: its first core call loads the Go library
// and starts the Go runtime, the most expensive step of a cold start, and the
// first frame needs none of it.
//
// It also holds the one WaffleStore and Preferences instance: the core's cache
// and the settings are process-wide, and two stores would show two different
// Todays (data/WaffleStore.kt).
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val store: WaffleStore by lazy { WaffleStore(this, preferences) }

    private val coreSetup = CountDownLatch(1)

    /// Blocks until the dev network and DNS servers are installed. Call it off
    /// the main thread, before building an OAuth client.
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
            // The Go runtime is up now, so opening the cache costs only the
            // open itself; doing it here takes it off the path to Today.
            store.prewarm()
            // The demo data is reseeded on launch, so no waffle of the cache
            // points at a recording any more: whatever is left belongs to a
            // process that is gone (killed mid-take or never sent).
            File(filesDir, "recordings").deleteRecursively()
        }, "waffle-core-setup").start()
        // SharedPreferences loads its file on a thread of its own once asked
        // for; asking now means the first screen to read a setting finds it
        // already in memory instead of waiting on the disk.
        getSharedPreferences(Preferences.FILE_NAME, MODE_PRIVATE)
    }
}
