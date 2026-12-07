import Foundation
import Network
import WaffleCore

/// Hands the core the nameservers the OS configured. Handle resolution needs
/// them because Go resolves DNS TXT records through its pure Go client, which
/// reads `/etc/resolv.conf` and, where that file carries no `nameserver` line,
/// falls back to a loopback stub that nothing listens on (spec/oauth.md §4).
///
/// Unlike the dev network this runs in every build: a real PDS needs a `_atproto`
/// TXT lookup, not just the test network.
enum DeviceDNS {
    /// Re-reports the servers whenever the network path changes (Wi-Fi to
    /// cellular, VPN up or down), as spec/oauth.md §4 requires.
    private static let monitor = NWPathMonitor()

    static func start() {
        install()
        monitor.pathUpdateHandler = { _ in install() }
        monitor.start(queue: DispatchQueue(label: "app.waffle.dns"))
    }

    static func install() {
        var error: NSError?
        if MobileSetDNSServers(WaffleDeviceDNSServers(), &error) == false {
            NSLog("Waffle: could not report the device's DNS servers: %@",
                  error?.localizedDescription ?? "unknown error")
        }
    }
}
