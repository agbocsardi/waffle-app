import SwiftUI

/// Direct restore prompt when a signed-in account already has a remote key
/// backup (new device) or its local keyring is damaged. Restoring is explicit:
/// the app never silently creates a replacement key identity.
struct KeyringRestoreView: View {
    let model: AuthModel
    @Environment(WaffleStore.self) private var store
    @Environment(\.dismiss) private var dismiss

    @State private var passphrase = ""
    @State private var isWorking = false
    @State private var message: String?

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    Text(
                        store.keyringRestoreMessage
                            ?? "Enter the backup passphrase for this account to unlock its encryption keys on this device."
                    )
                    .font(.callout)
                    .foregroundStyle(Theme.sub)
                }

                Section {
                    SecureField("Backup passphrase", text: $passphrase)
                        .textContentType(.password)
                    Button("Restore keys") {
                        Task { await restore() }
                    }
                    .disabled(isWorking || passphrase.isEmpty || model.session == nil)
                } footer: {
                    Text("This account already has published encryption keys. Creating a new keyring here would lock you out of earlier videos.")
                }

                if let message {
                    Section {
                        Text(message)
                            .font(.footnote)
                            .foregroundStyle(Theme.sub)
                    }
                }
            }
            .scrollContentBackground(.hidden)
            .background(Theme.Today.paper)
            .navigationTitle("Restore encryption keys")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Not now") { dismiss() }
                        .disabled(isWorking)
                }
            }
            .overlay {
                if isWorking {
                    ProgressView()
                }
            }
        }
    }

    private func restore() async {
        let passphrase = passphrase
        isWorking = true
        message = nil
        defer { isWorking = false }
        let outcome = await store.restoreKeyringFromRemote(passphrase: passphrase)
        guard model.session != nil else {
            dismiss()
            return
        }
        switch outcome {
        case .restored:
            self.passphrase = ""
            dismiss()
        case .cancelled:
            dismiss()
        case .failed(let failure):
            message = failure
        }
    }
}
