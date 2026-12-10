import SwiftUI

/// The two tabs. Only Send needs to name one, to land on Today.
enum AppTab: Hashable {
    case today
    case friends
}

/// The app shell: onboarding while signed out, the two tabs while signed in.
/// Sign-in stays `AuthModel`'s; only its screens are new.
struct RootView: View {
    @Environment(\.scenePhase) private var scenePhase
    @State private var model = AuthModel()
    @State private var preferences: Preferences
    @State private var store: WaffleStore
    @State private var tab = AppTab.today

    @MainActor
    init() {
        let preferences = Preferences()
        _preferences = State(initialValue: preferences)
        _store = State(initialValue: WaffleStore(preferences: preferences))
    }

    /// Who the store should be seeded for: nil while the Keychain has not
    /// answered, "" for the demo viewer when nobody is signed in.
    private var storeViewer: String? {
        if let session = model.session {
            return session.did
        }
        return model.hasLoaded ? "" : nil
    }

    var body: some View {
        Group {
            if model.session != nil {
                TabView(selection: $tab) {
                    Tab("Today", systemImage: "sun.max", value: AppTab.today) {
                        TodayView(model: model)
                    }
                    Tab("Friends", systemImage: "person.2", value: AppTab.friends) {
                        FriendsView(tab: $tab)
                    }
                }
            } else if model.hasLoaded {
                NavigationStack {
                    WelcomeView(model: model)
                }
            } else {
                // Blank until the Keychain has been read, so sign-in does not flash.
                Theme.paper.ignoresSafeArea()
            }
        }
        .tint(Theme.honey)
        .environment(store)
        .environment(preferences)
        .task { await model.load() }
        // The cache is seeded for whoever is signed in; signing in again starts
        // it over for that account. It waits for the Keychain answer, so a
        // launch never seeds the demo account first and then the real one.
        .task(id: storeViewer) {
            guard storeViewer != nil else { return }
            await store.start(viewerDID: model.session?.did, viewerHandle: nil)
            // Record opens faster with its session already configured. Not
            // running, so no camera light.
            if model.session != nil {
                CameraEngine.shared.prewarm()
            }
        }
        // The demo data is built from the current day, so coming back on a new
        // one re-seeds it rather than leaving yesterday on screen.
        .onChange(of: scenePhase) { _, phase in
            guard phase == .active else { return }
            Task { await store.refreshDayIfNeeded() }
        }
    }
}

#Preview {
    RootView()
}
