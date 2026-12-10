import SwiftUI

/// The two tabs. Only Send needs to name one, to land on Today.
enum AppTab: Hashable {
    case today
    case friends
}

/// The app shell: onboarding while signed out, the two tabs while signed in.
/// Sign-in stays `AuthModel`'s; only its screens are new.
struct RootView: View {
    @State private var model = AuthModel()
    @State private var preferences: Preferences
    @State private var store: SampleStore
    @State private var tab = AppTab.today

    @MainActor
    init() {
        let preferences = Preferences()
        _preferences = State(initialValue: preferences)
        _store = State(initialValue: SampleStore(preferences: preferences))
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
    }
}

#Preview {
    RootView()
}
