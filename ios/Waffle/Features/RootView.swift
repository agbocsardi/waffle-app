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
    @State private var showKeyringRestore = false

    @MainActor
    init() {
        let preferences = Preferences()
        _preferences = State(initialValue: preferences)
        _store = State(initialValue: WaffleStore(preferences: preferences))
    }

    /// Tracks account transitions after initial launch Keychain read.
    /// `nil` while loading; `""` when signed out; DID when signed in.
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
                if let session = model.session {
                    await startLive(session)
                } else {
                    await store.stop()
                }
                hasStartedStore = true
            }
        }
        // Account transitions after launch: sign-in opens a live client for that
        // DID; sign-out stops the client and clears in-memory state.
        .task(id: storeViewer) {
            guard storeViewer != nil else { return }
            if let session = model.session {
                await startLive(session)
            } else {
                await store.stop()
            }
        }
        // Foreground sync and upload resume for signed-in accounts.
        .onChange(of: scenePhase) { _, phase in
            guard phase == .active else { return }
            Task { await store.handleForeground() }
        }
        .onChange(of: store.keyringNeedsRestore) { _, needs in
            showKeyringRestore = needs && model.session != nil
        }
        .onChange(of: model.session?.did) { _, did in
            if did == nil {
                showKeyringRestore = false
            } else if store.keyringNeedsRestore {
                showKeyringRestore = true
            }
        }
        .sheet(isPresented: $showKeyringRestore) {
            KeyringRestoreView(model: model)
        }
    }

    private func startLive(_ session: StoredSession) async {
        let gen = model.sessionGeneration
        let authority = model.authority
        await store.startLive(
            session: session,
            sessionGeneration: gen,
            persistRotation: { rotated, expectedGeneration, isCurrent in
                try authority.persistRotation(
                    rotated,
                    expectedGeneration: expectedGeneration,
                    isCurrent: isCurrent
                )
            },
            onSessionRotated: { rotated, generation in
                await model.applyRotatedSession(rotated, generation: generation)
            },
            onReauthRequired: { message in
                await model.handleReauthRequired(message: message, expectedGeneration: gen) {
                    await store.stop()
                }
            }
        )
    }
}

#Preview {
    RootView()
}
