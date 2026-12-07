package app.waffle.android

import android.util.Log
import app.waffle.core.mobile.Mobile

// DevNetwork points the core at the local AT Protocol test network ("Snowglobe"),
// whose hosts answer only through an HTTP proxy and whose TLS chains to a
// private CA. Debug builds only: the proxy is a trust root for DID resolution,
// so a release build must not be able to install one (spec/oauth.md §4).
//
// The CA is the only part that changes per machine, and it arrives as a build
// config field read from the file named by WAFFLE_DEV_CA; with nothing named,
// DEV_NETWORK_CA_PEM is empty and the dev network stays off entirely.
object DevNetwork {
    // The tailnet host that fronts the test network, and the network's own PLC
    // directory: the proxy allows nothing else, and plc.directory would resolve
    // production DIDs.
    private const val PROXY_URL = "http://100.114.42.125:1080"
    private const val PLC_URL = "https://plc.waffle.local.snowglobe.at"
    private const val TAG = "WaffleDevNetwork"

    // install must run before the first OAuth client is created: the core reads
    // the override when it builds a client's transport, not per request.
    fun install() {
        val ca = BuildConfig.DEV_NETWORK_CA_PEM
        if (ca.isEmpty()) return
        try {
            Mobile.setDevNetwork(PROXY_URL, ca.toByteArray(), PLC_URL)
            Log.i(TAG, "OAuth clients now use the local test network via $PROXY_URL")
        } catch (e: Exception) {
            Log.e(TAG, "could not enable the local test network", e)
        }
    }
}
