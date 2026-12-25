import PhotosUI
import SwiftUI
import WaffleCore

/// Profile: photo, display name, time zone (`design/sketches/settings.html`).
/// Wired to `MobileProfileClient` for real fetch, save, and explicit Bluesky import.
struct ProfileView: View {
    private enum AvatarChange: Equatable {
        case unchanged
        case replaced
        case removed
    }

    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences

    @State private var photoItem: PhotosPickerItem?
    @State private var photoPickSequence = 0
    @State private var profileLoadSequence = 0
    @State private var blueskyPreview: ProfileSnapshot?
    @State private var fetchedHandle = ""
    @State private var existingAvatarCID = ""
    @State private var avatarMimeType = "image/jpeg"
    @State private var avatarChange: AvatarChange = .unchanged
    @State private var hasLoadedProfile = false
    @State private var isLoadingProfile = false
    @State private var isImportingBluesky = false
    @State private var isSaving = false
    @State private var statusMessage: String?

    var body: some View {
        @Bindable var preferences = preferences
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
                .disabled(isSaving || isImportingBluesky)
                if preferences.photoData != nil || (!existingAvatarCID.isEmpty && avatarChange != .removed) {
                    Button("Remove photo", role: .destructive) {
                        preferences.photoData = nil
                        avatarChange = .removed
                    }
                    .frame(maxWidth: .infinity)
                    .disabled(isSaving || isImportingBluesky)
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
                    .disabled(!canSave)
                }
            }
        }
        .task(id: model.session?.did) {
            await loadLiveProfile()
        }
        .onChange(of: photoItem) { _, item in
            guard let item else { return }
            let targetDID = model.session?.did
            let targetGen = model.sessionGeneration
            photoPickSequence += 1
            let pickSeq = photoPickSequence
            Task {
                guard let picked = try? await item.loadTransferable(type: Data.self) else { return }
                let stored = await Task.detached(priority: .userInitiated) {
                    AvatarPhoto.storable(picked)
                }.value
                guard !Task.isCancelled,
                      pickSeq == photoPickSequence,
                      isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
                if let stored {
                    preferences.photoData = stored
                    avatarMimeType = "image/jpeg"
                    avatarChange = .replaced
                }
            }
        }
    }

    private var canSave: Bool {
        hasLoadedProfile && !isLoadingProfile && !isSaving && !isImportingBluesky
    }

    private var displayHandle: String {
        if !fetchedHandle.isEmpty { return fetchedHandle }
        return store.me.handle
    }

    private func isStillActiveAccount(did: String?, generation: UInt64) -> Bool {
        if store.isDemoMode { return true }
        guard let did, !did.isEmpty else { return false }
        return model.sessionGeneration == generation
            && model.session?.did == did
            && store.activeAccountDID == did
    }

    private func loadLiveProfile() async {
        statusMessage = nil
        fetchedHandle = ""
        blueskyPreview = nil
        photoItem = nil

        guard !store.isDemoMode, let session = model.session else {
            hasLoadedProfile = true
            return
        }
        let targetDID = session.did
        let targetGen = model.sessionGeneration
        profileLoadSequence += 1
        let loadSeq = profileLoadSequence
        hasLoadedProfile = false
        isLoadingProfile = true
        avatarChange = .unchanged
        existingAvatarCID = ""
        avatarMimeType = "image/jpeg"

        do {
            let profile = try await ProfileService.shared.fetchProfile(did: targetDID)
            guard !Task.isCancelled,
                  loadSeq == profileLoadSequence,
                  isStillActiveAccount(did: targetDID, generation: targetGen) else {
                return
            }

            if !profile.handle.isEmpty {
                fetchedHandle = profile.handle
            }
            if !profile.fromBluesky {
                existingAvatarCID = profile.avatarCID
                if !profile.displayName.isEmpty {
                    preferences.displayName = profile.displayName
                }
                if !profile.timeZone.isEmpty, TimeZone(identifier: profile.timeZone) != nil {
                    preferences.timeZoneID = profile.timeZone
                    preferences.autoTimeZone = (profile.timeZone == TimeZone.current.identifier)
                }
                store.applyProfile(profile)

                // Hydrate existing server avatar bytes and MIME type so saving
                // name/timezone alone preserves the avatar instead of clearing it.
                if !profile.avatarCID.isEmpty, preferences.photoData == nil {
                    let blob = await ProfileService.shared.fetchVerifiedAvatarBlob(
                        pdsURL: session.pdsURL,
                        did: targetDID,
                        cid: profile.avatarCID
                    )
                    guard !Task.isCancelled,
                          loadSeq == profileLoadSequence,
                          isStillActiveAccount(did: targetDID, generation: targetGen) else {
                        return
                    }
                    if let blob {
                        preferences.photoData = blob.data
                        avatarMimeType = blob.mimeType
                    }
                }
            }
            hasLoadedProfile = true
            isLoadingProfile = false
        } catch {
            guard !Task.isCancelled,
                  loadSeq == profileLoadSequence,
                  isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
            isLoadingProfile = false
            statusMessage = "Couldn't load your profile: \(error.localizedDescription)"
            return
        }

        // Optional Bluesky preview runs after `isLoadingProfile` clears so a
        // slow AppView never blocks saving the user's profile.
        if !preferences.blueskyImportDismissed {
            if let preview = try? await ProfileService.shared.previewBlueskyImport(actor: targetDID) {
                guard !Task.isCancelled, isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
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
        let targetDID = model.session?.did
        let targetGen = model.sessionGeneration
        isImportingBluesky = true
        statusMessage = "Importing from Bluesky…"
        defer { isImportingBluesky = false }

        var downloadedPhoto: Data?
        if !preview.avatarURL.isEmpty {
            downloadedPhoto = await ProfileService.shared.downloadBlueskyAvatar(from: preview.avatarURL)
        }
        guard !Task.isCancelled, isStillActiveAccount(did: targetDID, generation: targetGen) else { return }

        if !preview.displayName.isEmpty {
            preferences.displayName = preview.displayName
        }
        if let downloadedPhoto {
            preferences.photoData = downloadedPhoto
            avatarMimeType = "image/jpeg"
            avatarChange = .replaced
        }
        preferences.blueskyImportDismissed = true
        blueskyPreview = nil
        statusMessage = "Imported from Bluesky. Tap Save to publish."
    }

    private func saveProfile() async {
        guard hasLoadedProfile, let initialSession = model.session else { return }
        let targetDID = initialSession.did
        let targetGen = model.sessionGeneration

        // Prevent silently clearing an existing server avatar if we couldn't
        // hydrate its bytes and the user did not explicitly remove/replace it.
        if avatarChange == .unchanged, !existingAvatarCID.isEmpty, preferences.photoData == nil {
            statusMessage = "Couldn't load your current photo to preserve it. Choose a photo or tap Remove photo before saving."
            return
        }

        isSaving = true
        statusMessage = "Saving profile…"
        defer { isSaving = false }

        let name = preferences.displayName.trimmingCharacters(in: .whitespacesAndNewlines)
        let tz = preferences.effectiveTimeZone.identifier
        let avatarBytes: Data? = avatarChange == .removed ? nil : preferences.photoData
        let avatarMime = avatarBytes == nil ? "" : avatarMimeType

        do {
            let fresh = try await model.freshSessionForRequest()
            guard !Task.isCancelled, isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
            if fresh.rotated {
                await store.notifyExternalSessionRotation(fresh.session, sessionGeneration: targetGen)
            }

            let saved = try await ProfileService.shared.saveProfile(
                session: fresh.session,
                displayName: name,
                timeZone: tz,
                avatarBytes: avatarBytes,
                avatarMime: avatarMime
            )
            guard !Task.isCancelled, isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
            existingAvatarCID = saved.avatarCID
            avatarChange = .unchanged
            store.applyProfile(saved)
            await store.scheduleRemindersIfEnabled()
            statusMessage = "Profile saved."
        } catch is CancellationError {
            return
        } catch {
            guard !Task.isCancelled, isStillActiveAccount(did: targetDID, generation: targetGen) else { return }
            let nsError = error as NSError
            if let authError = error as? AuthError, authError == .reauthRequired || authError == .keyUnavailable {
                statusMessage = authError.localizedDescription
                await model.handleReauthRequired(message: authError.localizedDescription, expectedGeneration: targetGen) {
                    await store.stop()
                }
                return
            }
            if MobileIsReauthRequired(nsError) {
                statusMessage = AuthError.reauthRequired.localizedDescription
                await model.handleReauthRequired(expectedGeneration: targetGen) {
                    await store.stop()
                }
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

    private static let all = TimeZone.knownTimeZoneIdentifiers.sorted()

    private var filtered: [String] {
        let needle = query.trimmingCharacters(in: .whitespaces)
        guard !needle.isEmpty else { return Self.all }
        return Self.all.filter { $0.localizedCaseInsensitiveContains(needle) }
    }
}
