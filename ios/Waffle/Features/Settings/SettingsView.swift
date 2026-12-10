import SwiftUI

/// Settings: opened from the avatar on Today (`design/sketches/settings.html`).
/// Short on purpose: notifications, playback, account.
struct SettingsView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @Environment(\.dismiss) private var dismiss

    #if DEBUG
    @State private var showEncryptedPlayback = false
    #endif

    var body: some View {
        @Bindable var preferences = preferences
        NavigationStack {
            Form {
                Section {
                    NavigationLink {
                        ProfileView()
                    } label: {
                        HStack(spacing: 12) {
                            Avatar(
                                name: preferences.displayName,
                                colorHex: store.me.colorHex,
                                photoData: preferences.photoData,
                                size: 50
                            )
                            VStack(alignment: .leading, spacing: 2) {
                                Text(preferences.displayName)
                                    .font(.subheadline.weight(.semibold))
                                // The session carries a DID, not a handle, so a
                                // signed-in account can have none to show.
                                if !store.me.handle.isEmpty {
                                    Text("@\(store.me.handle)")
                                        .font(.caption)
                                        .foregroundStyle(Theme.sub)
                                }
                            }
                        }
                        .padding(.vertical, 2)
                    }
                }

                Section("Notifications") {
                    Toggle("Waffle day reminder", isOn: $preferences.reminderOn)
                    DatePicker(
                        "Remind me at",
                        selection: $preferences.reminderTime,
                        displayedComponents: .hourAndMinute
                    )
                    Toggle("New waffles", isOn: $preferences.newWafflesOn)
                }

                Section("Watching") {
                    Toggle("Pause while I type", isOn: $preferences.pauseWhileTyping)
                }

                #if DEBUG
                // Spike only (spec/media.md): the encrypted demo from the Go
                // core through AVPlayer. Never in a Release build.
                Section("Developer") {
                    Button("Encrypted playback test") {
                        showEncryptedPlayback = true
                    }
                }
                #endif

                Section("Account") {
                    LabeledContent("Signed in", value: providerHost)
                    Button("Sign out", role: .destructive) {
                        Task {
                            await model.signOut()
                            dismiss()
                        }
                    }
                    .disabled(model.isBusy)
                }
            }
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
