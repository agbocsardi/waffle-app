import SwiftUI
import UIKit

/// Explicit export and restore flow for the account's post-quantum encryption
/// keyring using `KeyringStore`'s Argon2id passphrase backup APIs.
struct KeyringBackupView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store

    @State private var exportPassphrase = ""
    @State private var exportedBackup = ""
    @State private var restorePassphrase = ""
    @State private var restoreBackupText = ""
    @State private var statusMessage: String?
    @State private var isWorking = false

    var body: some View {
        Form {
            Section {
                SecureField("Backup passphrase", text: $exportPassphrase)
                    .textContentType(.newPassword)
                Button("Create encrypted backup") {
                    Task { await createBackup() }
                }
                .disabled(isWorking || exportPassphrase.isEmpty || model.session == nil)

                if !exportedBackup.isEmpty {
                    Button("Copy backup JSON") {
                        UIPasteboard.general.string = exportedBackup
                        statusMessage = "Encrypted backup copied. Store it safely with your passphrase."
                    }
                }
            } header: {
                Text("Back up your keys")
            } footer: {
                Text("Your encryption keys are sealed with your passphrase so you can restore them on a new device.")
            }

            Section {
                SecureField("Backup passphrase", text: $restorePassphrase)
                    .textContentType(.password)
                TextField("Paste backup JSON", text: $restoreBackupText, axis: .vertical)
                    .lineLimit(3...6)
                    .autocorrectionDisabled()
                    .textInputAutocapitalization(.never)
                Button("Restore keys") {
                    Task { await restoreBackup() }
                }
                .disabled(isWorking || restorePassphrase.isEmpty || restoreBackupText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.session == nil)
            } header: {
                Text("Restore from backup")
            } footer: {
                Text("Restoring replaces this device's local keyring atomically with the keys from your backup.")
            }

            if let statusMessage {
                Section {
                    Text(statusMessage)
                        .font(.footnote)
                        .foregroundStyle(Theme.sub)
                }
            }
        }
        .navigationTitle("Encryption keys")
        .navigationBarTitleDisplayMode(.inline)
    }

    private func createBackup() async {
        guard let did = model.session?.did else { return }
        let passphrase = exportPassphrase
        isWorking = true
        defer { isWorking = false }

        do {
            let data = try await Task.detached(priority: .userInitiated) {
                try KeyringStore.sealPassphraseBackup(forDID: did, passphrase: passphrase)
            }.value
            guard model.session?.did == did else { return }
            exportedBackup = String(decoding: data, as: UTF8.self)
            exportPassphrase = ""
            if let publishError = await store.publishPassphraseBackup(data) {
                statusMessage = "Encrypted backup created. Tap Copy backup JSON to save it. Publishing failed: \(publishError)"
            } else {
                statusMessage = "Encrypted backup created and published to your account. Tap Copy backup JSON to save it too."
            }
        } catch {
            statusMessage = "Couldn't create backup: \(error.localizedDescription)"
        }
    }

    private func restoreBackup() async {
        guard let did = model.session?.did else { return }
        let passphrase = restorePassphrase
        let backupData = Data(restoreBackupText.trimmingCharacters(in: .whitespacesAndNewlines).utf8)
        isWorking = true
        defer { isWorking = false }

        do {
            let restored = try await Task.detached(priority: .userInitiated) {
                KeyringHandle(raw: try KeyringStore.restore(forDID: did, passphrase: passphrase, backupJSON: backupData))
            }.value
            guard model.session?.did == did else { return }
            await store.applyRestoredKeyring(restored.raw, forDID: did)
            restorePassphrase = ""
            restoreBackupText = ""
            statusMessage = "Encryption keys restored."
        } catch {
            statusMessage = "Couldn't restore keys: \(error.localizedDescription)"
        }
    }
}
