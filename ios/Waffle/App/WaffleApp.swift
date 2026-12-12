import SwiftUI
import UIKit

@main
struct WaffleApp: App {
    init() {
        // Started here, finished off the main thread: the first call into the
        // core waits for the Go runtime to start, which would otherwise hold
        // up the first frame. `AuthService` waits for it before it builds an
        // OAuth client.
        CoreSetup.start()
        MediaAudio.setUp()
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

/// The process-wide settings the core reads when it builds an OAuth client's
/// transport: the dev network (debug only) and the device's DNS servers.
enum CoreSetup {
    private static let done = Task.detached(priority: .userInitiated) {
        DevNetwork.install()
        DeviceDNS.start()
    }

    static func start() {
        _ = done
    }

    /// Returns once both settings have landed.
    static func ready() async {
        await done.value
    }
}
