import SwiftUI

/// Settings: opened from the avatar on Today (`design/sketches/settings.html`).
/// Short on purpose: notifications, playback, account.
struct SettingsView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @Environment(\.dismiss) private var dismiss
    @State private var showKeyringRestore = false

    #if DEBUG
    @State private var showEncryptedPlayback = false
    #endif

    var body: some View {
        @Bindable var preferences = preferences
        NavigationStack {
            Form {
                Section {
                    NavigationLink {
                        ProfileView(model: model)
                    } label: {
                        HStack(spacing: 12) {
                            Avatar(
                                name: preferences.displayName.isEmpty ? store.me.name : preferences.displayName,
                                colorHex: store.me.colorHex,
                                photoData: preferences.photoData,
                                size: 50
                            )
                            VStack(alignment: .leading, spacing: 2) {
                                Text(preferences.displayName.isEmpty ? (store.me.name.isEmpty ? "Set up profile" : store.me.name) : preferences.displayName)
                                    .font(.subheadline.weight(.semibold))
                                // The session carries a DID, not a handle, so a
                                // signed-in account can have none to show.
                                if !store.me.handle.isEmpty {
                                    Text("@\(store.me.handle)")
                                        .font(.caption)
                                        .foregroundStyle(Theme.Today.sub)
                                }
                            }
                        }
                        .padding(.vertical, 2)
                    }
                }
                .listRowBackground(Theme.Today.raised)

                Section("Notifications") {
                    Toggle("Check-in reminder", isOn: $preferences.reminderOn)
                    DatePicker(
                        "Remind me at",
                        selection: $preferences.reminderTime,
                        displayedComponents: .hourAndMinute
                    )
                    Toggle("New videos", isOn: $preferences.newWafflesOn)
                }
                .listRowBackground(Theme.Today.raised)

                Section("Watching") {
                    Toggle("Pause while I type", isOn: $preferences.pauseWhileTyping)
                }
                .listRowBackground(Theme.Today.raised)

                #if DEBUG
                // Spike only (spec/media.md): the encrypted demo from the Go
                // core through AVPlayer. Never in a Release build.
                Section("Developer") {
                    Button("Encrypted playback test") {
                        showEncryptedPlayback = true
                    }
                }
                .listRowBackground(Theme.Today.raised)
                #endif

                Section("Account") {
                    LabeledContent("Signed in", value: providerHost)
                    if !store.isDemoMode, model.session != nil {
                        if store.keyringNeedsRestore {
                            Button("Restore encryption keys…") {
                                showKeyringRestore = true
                            }
                        }
                        NavigationLink("Encryption key backup") {
                            KeyringBackupView(model: model)
                        }
                        if let setupError = store.keyringSetupError {
                            Text(setupError)
                                .font(.footnote)
                                .foregroundStyle(Theme.Today.sub)
                        }
                    }
                    Button("Sign out", role: .destructive) {
                        Task {
                            await model.signOut(beforeCleanup: {
                                await store.stop()
                            })
                            dismiss()
                        }
                    }
                    .disabled(model.isBusy)
                }
                .listRowBackground(Theme.Today.raised)
            }
            .scrollContentBackground(.hidden)
            .background(Theme.Today.paper)
            .tint(Theme.Today.moss)
            .navigationTitle("Settings")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Done") { dismiss() }
                }
            }
            .overlay {
                if model.isBusy {
                    ProgressView()
                }
            }
            .onChange(of: preferences.reminderOn) { _, _ in
                Task { await store.scheduleRemindersIfEnabled() }
            }
            .onChange(of: preferences.reminderMinutes) { _, _ in
                Task { await store.scheduleRemindersIfEnabled() }
            }
            .onChange(of: preferences.autoTimeZone) { _, _ in
                Task { await store.scheduleRemindersIfEnabled() }
            }
            .onChange(of: preferences.timeZoneID) { _, _ in
                Task { await store.scheduleRemindersIfEnabled() }
            }
            .sheet(isPresented: $showKeyringRestore) {
                KeyringRestoreView(model: model)
            }
            #if DEBUG
            .fullScreenCover(isPresented: $showEncryptedPlayback) {
                EncryptedPlaybackTestView()
            }
            #endif
        }
    }

    /// The account's provider, not an internal id.
    private var providerHost: String {
        guard let pds = model.session?.pdsURL, let url = URL(string: pds) else { return "—" }
        return url.host() ?? pds
    }
}
