package app.waffle.android

import android.app.Application

// WaffleApplication wires the two things the core cannot find on its own before
// any screen asks for an OAuth client: the device's nameservers, and (in debug
// builds only) the local AT Protocol test network. Both are process-wide, and
// the core reads them when it builds a client, so this has to run before the
// first AuthRepository call.
class WaffleApplication : Application() {
    override fun onCreate() {
        super.onCreate()
        DevNetwork.install()
        DnsServers.install(this)
    }
}
