package app.waffle.android

import android.app.Application
import app.waffle.android.sample.Preferences
import app.waffle.android.sample.SampleStore

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for an OAuth client: the device's nameservers, and (in debug
// builds only) the local AT Protocol test network. Both are process-wide, and
// the core reads them when it builds a client, so this has to run before the
// first AuthRepository call.
//
// It also holds the one SampleStore and Preferences instance: round 1a's sample
// data and settings are process-wide too, and two stores would show two
// different Todays (sample/SampleStore.kt is temporary).
class WaffleApplication : Application() {
    val preferences: Preferences by lazy { Preferences(this) }
    val sample: SampleStore by lazy { SampleStore(preferences) }

    override fun onCreate() {
        super.onCreate()
        DevNetwork.install()
        DnsServers.install(this)
        // The sample store lives only in memory, so any recording left on disk
        // belongs to a process that is gone (killed mid-take or never sent).
        Thread { java.io.File(filesDir, "recordings").deleteRecursively() }.start()
    }
}
