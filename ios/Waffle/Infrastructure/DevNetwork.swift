import Foundation
import WaffleCore

/// Points the core at a local AT Protocol test network ("Snowglobe"): an HTTP
/// proxy that is the only way to reach its hosts, the private CA their TLS
/// chains to, and the network's own PLC directory (spec/oauth.md §4).
///
/// Debug builds only. The proxy answers `plc.directory`, so installing one makes
/// it a trust root for DID resolution; a release build must not be able to.
///
/// The CA is not committed: `project.yml` copies the file named by the
/// `WAFFLE_DEV_CA` build-time variable into the debug bundle as `dev-ca.pem`
/// (docs/dev-snowglobe.md). With no such file the dev network stays off, which is
/// the normal case.
enum DevNetwork {
    static func install() {
        #if DEBUG
        // The proxy's host and the test network's PLC directory are not secrets
        // and never change per machine; only the CA does.
        let proxyURL = "http://100.114.42.125:1080"
        let plcURL = "https://plc.waffle.local.snowglobe.at"

        guard let caURL = Bundle.main.url(forResource: "dev-ca", withExtension: "pem"),
              let caPEM = try? Data(contentsOf: caURL),
              caPEM.isEmpty == false
        else { return }

        var error: NSError?
        if MobileSetDevNetwork(proxyURL, caPEM, plcURL, &error) == false {
            NSLog("Waffle: could not enable the local test network: %@",
                  error?.localizedDescription ?? "unknown error")
        }
        #endif
    }
}
