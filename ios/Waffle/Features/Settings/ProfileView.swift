import PhotosUI
import SwiftUI

/// Profile: photo, display name, time zone (`design/sketches/settings.html`).
struct ProfileView: View {
    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @State private var photoItem: PhotosPickerItem?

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
            if !preferences.blueskyImportDismissed {
                Section {
                    blueskyCard(preferences: preferences)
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
                // The session carries a DID, not a handle, so a signed-in account
                // can have none to show.
                if !store.me.handle.isEmpty {
                    Text("@\(store.me.handle)")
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
        }
        .navigationTitle("Profile")
        .navigationBarTitleDisplayMode(.inline)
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

    /// The one offer to import the Bluesky profile's name and photo. Either
    /// answer is remembered, so it never asks twice.
    private func blueskyCard(preferences: Preferences) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 10) {
                Avatar(name: store.me.name, colorHex: store.me.colorHex, size: 34)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Use your Bluesky profile?")
                        .font(.subheadline.weight(.semibold))
                    Text("\(store.me.name) · photo and name")
                        .font(.caption)
                        .foregroundStyle(Theme.sub)
                }
            }
            HStack(spacing: 8) {
                Button {
                    preferences.displayName = store.me.name
                    preferences.blueskyImportDismissed = true
                } label: {
                    Text("Use it")
                        .font(.footnote.weight(.semibold))
                        .padding(.horizontal, 14)
                        .padding(.vertical, 8)
                }
                .buttonStyle(WaffleButtonStyle(kind: .primary))

                Button {
                    preferences.blueskyImportDismissed = true
                } label: {
                    Text("Not now")
                        .font(.footnote.weight(.semibold))
                        .padding(.horizontal, 14)
                        .padding(.vertical, 8)
                }
                .buttonStyle(WaffleButtonStyle(kind: .secondary))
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
