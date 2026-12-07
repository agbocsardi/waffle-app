package app.waffle.android

import android.content.Context
import android.net.ConnectivityManager
import android.net.LinkProperties
import android.net.Network
import android.util.Log
import app.waffle.core.mobile.Mobile

// DnsServers hands the core the device's nameservers. It needs them for AT
// Protocol handle resolution: Go resolves DNS TXT records through its pure Go
// client, which reads /etc/resolv.conf, and an Android app has no such file, so
// without this call every `_atproto` lookup falls back to a loopback stub and
// fails (spec/oauth.md §4). This runs in every build; a real PDS needs it too.
//
// Nameservers belong to the network rather than to the app, so they are handed
// over on each change of the default network instead of once at start.
object DnsServers {
    private const val TAG = "WaffleDns"

    fun install(context: Context) {
        val manager = context.getSystemService(ConnectivityManager::class.java) ?: return
        report(manager, manager.activeNetwork)
        manager.registerDefaultNetworkCallback(object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) = report(manager, network)

            override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) =
                report(manager, network)

            override fun onLost(network: Network) = report(manager, null)
        })
    }

    // report gives the core the network's current servers. No network, or one
    // that resolves names some other way (Private DNS, an intercepting VPN),
    // clears the override, which puts the core back on the system resolver.
    private fun report(manager: ConnectivityManager, network: Network?) {
        val servers = network?.let { manager.getLinkProperties(it) }?.dnsServers.orEmpty()
            .mapNotNull { it.hostAddress }
            .joinToString(",")
        try {
            Mobile.setDNSServers(servers)
        } catch (e: Exception) {
            // A rejected list is the core's to refuse; the previous servers stay
            // in place, so handle resolution degrades the way it would without
            // this call rather than breaking.
            Log.w(TAG, "could not report the device's DNS servers", e)
        }
    }
}
