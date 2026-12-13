import SwiftUI

/// Sign in: one handle field, one button, inline status. Real sign-in, unchanged
/// (`AuthModel.signIn`); `design/ui-build.md` screen 2.
struct SignInView: View {
    @Bindable var model: AuthModel
    @State private var showExplainer = false

    var body: some View {
        ZStack {
            Theme.Today.paper.ignoresSafeArea()
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    Text("Sign in")
                        .font(.system(size: 26, weight: .bold))
                        .tracking(-0.5)
                    Text("Use your Bluesky handle, or any other AT Protocol account.")
                        .font(.callout)
                        .foregroundStyle(Theme.Today.sub)
                        .padding(.top, 8)

                    HStack(spacing: 2) {
                        Text("@").foregroundStyle(Theme.Today.sub)
                        TextField("robin.bsky.social", text: $model.input)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.URL)
                            .submitLabel(.go)
                            .disabled(model.isBusy)
                            .onSubmit(submit)
                    }
                    .padding(.horizontal, 14)
                    .frame(height: 50)
                    .background(Theme.Today.raised, in: .rect(cornerRadius: 14))
                    .overlay {
                        RoundedRectangle(cornerRadius: 14).strokeBorder(Theme.Today.moss, lineWidth: 1.5)
                    }
                    .padding(.top, 22)

                    Text("Your provider's page opens next. Sippy never sees your password.")
                        .font(.footnote)
                        .foregroundStyle(Theme.Today.sub)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.top, 8)

                    if model.isBusy || model.status != nil {
                        HStack(spacing: 8) {
                            if model.isBusy {
                                ProgressView().controlSize(.small)
                            }
                            Text(model.status ?? "Working…")
                                .font(.footnote)
                                .foregroundStyle(Theme.Today.sub)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        .padding(.top, 14)
                    }

                    Button(action: submit) {
                        Text("Continue")
                            .font(.system(size: 16, weight: .semibold))
                            .frame(maxWidth: .infinity)
                            .frame(height: 50)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .today))
                    .disabled(model.isBusy || handle.isEmpty)
                    .padding(.top, 24)

                    Button("How accounts work") { showExplainer = true }
                        .font(.footnote.weight(.semibold))
                        .tint(Theme.Today.moss)
                        .frame(maxWidth: .infinity)
                        .padding(.top, 14)
                }
                .padding(20)
            }
        }
        .navigationTitle("")
        .navigationBarTitleDisplayMode(.inline)
        .sheet(isPresented: $showExplainer) {
            AccountsExplainerSheet()
        }
    }

    private var handle: String {
        model.input.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private func submit() {
        guard !model.isBusy, !handle.isEmpty else { return }
        // The field shows the "@"; the account identifier does not carry it.
        model.input = handle.hasPrefix("@") ? String(handle.dropFirst()) : handle
        Task { await model.signIn() }
    }
}

#Preview {
    NavigationStack {
        SignInView(model: AuthModel())
    }
}
