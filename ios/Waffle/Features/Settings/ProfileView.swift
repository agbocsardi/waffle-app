import PhotosUI
import SwiftUI
import WaffleCore

/// Profile: photo, display name, time zone (`design/sketches/settings.html`).
/// Wired to `MobileProfileClient` for real fetch, save, and explicit Bluesky import.
struct ProfileView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences

    @State private var photoItem: PhotosPickerItem?
    @State private var blueskyPreview: ProfileSnapshot?
    @State private var fetchedHandle = ""
    @State private var isLoadingProfile = false
    @State private var isImportingBluesky = false
    @State private var isSaving = false
    @State private var statusMessage: String?

    var body: some View {
        @Bindable var preferences = preferences
        // PhotosPicker's label closure is `@Sendable`, so it gets a plain value
        // instead of the preferences object.
        let photoLabel = PhotoLabel(
            name: preferences.displayName,
            colorHex: store.me.colorHex,
            photoData: preferences.photoData
        )
        Form {
            if !preferences.blueskyImportDismissed, let preview = blueskyPreview {
                Section {
                    blueskyCard(preview: preview, preferences: preferences)
                }
            }

            Section {
                PhotosPicker(selection: $photoItem, matching: .images) {
                    photoLabel
                }
            }

            Section {
                TextField("Display name", text: $preferences.displayName)
                    .textInputAutocapitalization(.words)
            } header: {
                Text("Name")
            } footer: {
                if !displayHandle.isEmpty {
                    Text("@\(displayHandle)")
                }
            }

            Section {
                Toggle("Set automatically", isOn: $preferences.autoTimeZone)
                if preferences.autoTimeZone {
                    // Nothing to choose: the device's zone, shown, not a link.
                    HStack {
                        Text(preferences.effectiveTimeZone.wafflePlaceName)
                        Spacer()
                        Text(Formats.time(.now, in: preferences.effectiveTimeZone))
                            .foregroundStyle(Theme.sub)
                    }
                    .accessibilityElement(children: .combine)
                } else {
                    NavigationLink {
                        TimeZonePicker()
                    } label: {
                        HStack {
                            Text(preferences.effectiveTimeZone.wafflePlaceName)
                            Spacer()
                            Text(Formats.time(.now, in: preferences.effectiveTimeZone))
                                .foregroundStyle(Theme.sub)
                        }
                    }
                }
            } header: {
                Text("Time zone")
            } footer: {
                Text("Friends see your local time next to your waffles.")
            }

            if let statusMessage {
                Section {
                    HStack(spacing: 8) {
                        if isSaving || isLoadingProfile || isImportingBluesky {
                            ProgressView().controlSize(.small)
                        }
                        Text(statusMessage)
                            .font(.footnote)
                            .foregroundStyle(Theme.sub)
                    }
                }
            }
        }
        .navigationTitle("Profile")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            if !store.isDemoMode, model.session != nil {
                ToolbarItem(placement: .confirmationAction) {
                    Button(isSaving ? "Saving…" : "Save") {
                        Task { await saveProfile() }
                    }
                    .disabled(isSaving || isImportingBluesky)
                }
            }
        }
        .task {
            await loadLiveProfile()
        }
        .onChange(of: photoItem) { _, item in
            guard let item else { return }
            Task {
                guard let picked = try? await item.loadTransferable(type: Data.self) else { return }
                let stored = await Task.detached(priority: .userInitiated) {
                    AvatarPhoto.storable(picked)
                }.value
                if let stored {
                    preferences.photoData = stored
                }
            }
        }
    }

    private var displayHandle: String {
        if !fetchedHandle.isEmpty { return fetchedHandle }
        return store.me.handle
    }

    private func loadLiveProfile() async {
        guard !store.isDemoMode, let session = model.session else { return }
        isLoadingProfile = true
        defer { isLoadingProfile = false }

        do {
            let profile = try await ProfileService.shared.fetchProfile(did: session.did)
            if !profile.handle.isEmpty {
                fetchedHandle = profile.handle
            }
            if !profile.fromBluesky {
                if !profile.displayName.isEmpty {
                    preferences.displayName = profile.displayName
                }
                if !profile.timeZone.isEmpty, TimeZone(identifier: profile.timeZone) != nil {
                    preferences.timeZoneID = profile.timeZone
                    preferences.autoTimeZone = (profile.timeZone == TimeZone.current.identifier)
                }
                store.applyProfile(profile)
            }
        } catch {
            statusMessage = "Couldn't load your profile: \(error.localizedDescription)"
        }

        if !preferences.blueskyImportDismissed {
            if let preview = try? await ProfileService.shared.previewBlueskyImport(actor: session.did) {
                if !preview.handle.isEmpty {
                    fetchedHandle = preview.handle
                }
                if !preview.displayName.isEmpty || !preview.avatarURL.isEmpty {
                    blueskyPreview = preview
                }
            }
        }
    }

    private func importFromBluesky(_ preview: ProfileSnapshot) async {
        isImportingBluesky = true
        statusMessage = "Importing from Bluesky…"
        defer { isImportingBluesky = false }

        if !preview.displayName.isEmpty {
            preferences.displayName = preview.displayName
        }
        if !preview.avatarURL.isEmpty,
           let photo = await ProfileService.shared.downloadBlueskyAvatar(from: preview.avatarURL) {
            preferences.photoData = photo
        }
        preferences.blueskyImportDismissed = true
        blueskyPreview = nil
        statusMessage = "Imported from Bluesky. Tap Save to publish."
    }

    private func saveProfile() async {
        guard let session = model.session else { return }
        isSaving = true
        statusMessage = "Saving profile…"
        defer { isSaving = false }

        let name = preferences.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        let tz = preferences.effectiveTimeZone.identifier
        let avatarBytes = preferences.photoData
        let avatarMime = avatarBytes == nil ? "" : "image/jpeg"

        do {
            let saved = try await ProfileService.shared.saveProfile(
                session: session,
                displayName: name,
                timeZone: tz,
                avatarBytes: avatarBytes,
                avatarMime: avatarMime
            )
            store.applyProfile(saved)
            statusMessage = "Profile saved."
        } catch {
            let nsError = error as NSError
            if MobileIsReauthRequired(nsError) {
                statusMessage = AuthError.reauthRequired.localizedDescription
                await store.stop()
                await model.handleReauthRequired()
                return
            }
            statusMessage = "Couldn't save profile: \(error.localizedDescription)"
        }
    }

    /// The one offer to import the Bluesky profile's name and photo. Either
    /// answer is remembered, so it never asks twice.
    private func blueskyCard(preview: ProfileSnapshot, preferences: Preferences) -> some View {
        let previewName = preview.displayName.isEmpty ? preview.handle : preview.displayName
        return VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 10) {
                Avatar(name: previewName, colorHex: store.me.colorHex, size: 34)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Use your Bluesky profile?")
                        .font(.subheadline.weight(.semibold))
                    Text("\(previewName) · photo and name")
                        .font(.caption)
                        .foregroundStyle(Theme.sub)
                }
            }
            HStack(spacing: 8) {
                Button {
                    Task { await importFromBluesky(preview) }
                } label: {
                    Text("Use it")
                        .font(.footnote.weight(.semibold))
                        .padding(.horizontal, 14)
                        .padding(.vertical, 8)
                }
                .buttonStyle(WaffleButtonStyle(kind: .primary))
                .disabled(isImportingBluesky || isSaving)

                Button {
                    preferences.blueskyImportDismissed = true
                    blueskyPreview = nil
                } label: {
                    Text("Not now")
                        .font(.footnote.weight(.semibold))
                        .padding(.horizontal, 14)
                        .padding(.vertical, 8)
                }
                .buttonStyle(WaffleButtonStyle(kind: .secondary))
                .disabled(isImportingBluesky || isSaving)
            }
        }
        .padding(.vertical, 2)
    }
}

/// The photo picker's label: the avatar and "Change photo". Kept to plain values
/// so `PhotosPicker`'s `@Sendable` label closure can capture it.
private struct PhotoLabel: View {
    let name: String
    let colorHex: UInt32
    let photoData: Data?

    var body: some View {
        VStack(spacing: 8) {
            Avatar(name: name, colorHex: colorHex, photoData: photoData, size: 78)
            Text("Change photo")
                .font(.footnote.weight(.semibold))
                .foregroundStyle(Theme.honey)
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 6)
    }
}

/// Every zone the system knows, searchable by identifier.
private struct TimeZonePicker: View {
    @Environment(Preferences.self) private var preferences
    @Environment(\.dismiss) private var dismiss
    @State private var query = ""

    var body: some View {
        List(filtered, id: \.self) { identifier in
            Button {
                preferences.timeZoneID = identifier
                preferences.autoTimeZone = false
                dismiss()
            } label: {
                HStack {
                    Text(identifier.replacingOccurrences(of: "_", with: " "))
                        .foregroundStyle(identifier == preferences.timeZoneID ? Theme.honey : Color.primary)
                    Spacer()
                    if let zone = TimeZone(identifier: identifier) {
                        Text(Formats.time(.now, in: zone))
                            .font(.footnote)
                            .foregroundStyle(Theme.sub)
                    }
                }
            }
        }
        .searchable(text: $query, prompt: "Search time zones")
        .navigationTitle("Time zone")
        .navigationBarTitleDisplayMode(.inline)
    }

    /// Sorted once, not on every keystroke.
    private static let all = TimeZone.knownTimeZoneIdentifiers.sorted()

    private var filtered: [String] {
        let needle = query.trimmingCharacters(in: .whitespaces)
        guard !needle.isEmpty else { return Self.all }
        return Self.all.filter { $0.localizedCaseInsensitiveContains(needle) }
    }
}
