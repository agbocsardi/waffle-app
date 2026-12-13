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
    @State private var hasStartedStore = false

    @MainActor
    init() {
        let preferences = Preferences()
        _preferences = State(initialValue: preferences)
        _store = State(initialValue: WaffleStore(preferences: preferences))
    }

    /// Later account changes: the launch callback owns the initial seed.
    /// "" means the demo viewer when nobody is signed in.
    private var storeViewer: String? {
        guard model.hasLoaded else { return nil }
        return model.session?.did ?? ""
    }

    var body: some View {
        Group {
            if model.session != nil, hasStartedStore {
                TabView(selection: $tab) {
                    Tab("Today", systemImage: "sun.max", value: AppTab.today) {
                        TodayView(model: model)
                    }
                    Tab("Friends", systemImage: "person.2", value: AppTab.friends) {
                        FriendsView(tab: $tab)
                    }
                }
            } else if model.session == nil, model.hasLoaded {
                NavigationStack {
                    WelcomeView(model: model)
                }
            } else {
                // Match the launch screen until the initial local data is ready,
                // so neither sign-in nor empty signed-in tabs flash first.
                Theme.paper.ignoresSafeArea()
            }
        }
        .tint(Theme.Today.moss)
        .environment(store)
        .environment(preferences)
        .task {
            await model.load {
                // Read the local screens alongside any token refresh, and
                // publish them before the initial tab hierarchy is built.
                await store.start(viewerDID: model.session?.did, viewerHandle: nil)
                hasStartedStore = true
            }
        }
        // The cache is seeded for whoever is signed in; signing in again starts
        // it over for that account. It waits for the Keychain answer, so a
        // launch never seeds the demo account first and then the real one.
        .task(id: storeViewer) {
            guard storeViewer != nil else { return }
            await store.start(viewerDID: model.session?.did, viewerHandle: nil)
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
