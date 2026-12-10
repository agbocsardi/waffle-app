import SwiftUI

/// The app shell: onboarding while signed out, the two tabs while signed in.
/// Sign-in stays `AuthModel`'s; only its screens are new.
struct RootView: View {
    @State private var model = AuthModel()
    @State private var preferences: Preferences
    @State private var store: SampleStore

    @MainActor
    init() {
        let preferences = Preferences()
        _preferences = State(initialValue: preferences)
        _store = State(initialValue: SampleStore(preferences: preferences))
    }

    var body: some View {
        Group {
            if model.session != nil {
                TabView {
                    Tab("Today", systemImage: "sun.max") {
                        TodayView(model: model)
                    }
                    Tab("Friends", systemImage: "person.2") {
                        FriendsView()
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
    }
}

#Preview {
    RootView()
}
