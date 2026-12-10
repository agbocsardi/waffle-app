import SwiftUI
import UIKit

@main
struct WaffleApp: App {
    init() {
        // Both are process-wide settings the core reads when it builds an OAuth
        // client's transport, so they have to land before any view asks for one.
        DevNetwork.install()
        DeviceDNS.start()
        // Large titles sit a touch tighter than the system's
        // (`design/ui-build.md`, "Polish (round 1c)"). Only the tracking is set,
        // so the system font, weight and Dynamic Type stay.
        UINavigationBar.appearance().largeTitleTextAttributes = [.kern: -0.5]
    }

    var body: some Scene {
        WindowGroup {
            RootView()
        }
    }
}
