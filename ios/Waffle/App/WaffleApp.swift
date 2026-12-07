import SwiftUI

@main
struct WaffleApp: App {
    init() {
        // Both are process-wide settings the core reads when it builds an OAuth
        // client's transport, so they have to land before any view asks for one.
        DevNetwork.install()
        DeviceDNS.install()
    }

    var body: some Scene {
        WindowGroup {
            ContentView()
        }
    }
}
