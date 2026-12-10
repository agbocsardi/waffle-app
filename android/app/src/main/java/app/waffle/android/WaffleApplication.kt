package app.waffle.android

import android.app.Application
import app.waffle.android.data.Preferences
import app.waffle.android.data.WaffleStore

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for an OAuth client: the device's nameservers, and (in debug
// builds only) the local AT Protocol test network. Both are process-wide, and
// the core reads them when it builds a client, so this has to run before the
// first AuthRepository call.
//
// It also holds the one WaffleStore and Preferences instance: the core's cache
// and the settings are process-wide, and two stores would show two different
// Todays (data/WaffleStore.kt).
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val store: WaffleStore by lazy { WaffleStore(this, preferences) }

    override fun onCreate() {
        super.onCreate()
        DevNetwork.install()
        DnsServers.install(this)
        // The demo data is reseeded on launch, so no waffle of the cache points
        // at a recording any more: whatever is left belongs to a process that is
        // gone (killed mid-take or never sent).
        Thread { java.io.File(filesDir, "recordings").deleteRecursively() }.start()
    }
}
