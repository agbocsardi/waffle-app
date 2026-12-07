import SwiftUI

/// Sign-in: one field for what the user already has (a handle, a DID, or their
/// PDS host), one button, and inline status. No alerts for normal feedback.
struct SignInView: View {
    @Bindable var model: AuthModel

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Sign in to your PDS")
                .font(.title3.weight(.semibold))

            Text("Waffle signs in with your AT Protocol account and keeps the session on this device.")
                .font(.callout)
                .foregroundStyle(.secondary)

            TextField("alice.bsky.social", text: $model.input)
                .textFieldStyle(.roundedBorder)
                .textInputAutocapitalization(.never)
                .autocorrectionDisabled()
                .keyboardType(.URL)
                .submitLabel(.go)
                .disabled(model.isBusy)
                .onSubmit { submit() }

            Button(action: submit) {
                Text("Sign in")
                    .frame(maxWidth: .infinity)
            }
            .buttonStyle(.borderedProminent)
            .disabled(model.isBusy || model.input.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)

            if model.isBusy || model.status != nil {
                HStack(spacing: 8) {
                    if model.isBusy {
                        ProgressView()
                            .controlSize(.small)
                    }
                    Text(model.status ?? "Working…")
                        .font(.footnote)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private func submit() {
        Task { await model.signIn() }
    }
}
