import SwiftUI

/// First run: the logo, one line, and the two ways in (`design/sketches/welcome.html`).
struct WelcomeView: View {
    @Bindable var model: AuthModel
    @State private var showExplainer = false

    var body: some View {
        ScrollView {
            VStack(spacing: 0) {
                Image("SippyMug")
                    .resizable()
                    .scaledToFit()
                    .frame(width: 132)
                    .accessibilityHidden(true)
                Image("SippyWordmark")
                    .renderingMode(.template)
                    .resizable()
                    .scaledToFit()
                    .frame(width: 148)
                    .foregroundStyle(Theme.Today.moss)
                    .accessibilityLabel("Sippy")
                    .padding(.top, 14)
                Text("A short video for each friend, once a week.")
                    .font(.body)
                    .foregroundStyle(Theme.Today.sub)
                    .multilineTextAlignment(.center)
                    .frame(maxWidth: 260)
                    .padding(.top, 12)
                VStack(spacing: 10) {
                    NavigationLink {
                        SignInView(model: model)
                    } label: {
                        Text("Sign in")
                            .font(.body.weight(.semibold))
                            .frame(maxWidth: .infinity)
                            .frame(minHeight: 50)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .today))

                    NavigationLink {
                        CreateAccountView(model: model)
                    } label: {
                        Text("Create an account")
                            .font(.body.weight(.semibold))
                            .frame(maxWidth: .infinity)
                            .frame(minHeight: 50)
                    }
                    .buttonStyle(.bordered)
                    .buttonBorderShape(.capsule)
                    .controlSize(.small)

                    Button("How accounts work") { showExplainer = true }
                        .font(.footnote.weight(.semibold))
                        .frame(minHeight: 44)
                }
                .padding(.top, 36)
            }
            .frame(maxWidth: 360)
            .padding(.horizontal, 24)
            .padding(.vertical, 32)
            .frame(maxWidth: .infinity)
        }
        .defaultScrollAnchor(.center, for: .alignment)
        .scrollBounceBehavior(.basedOnSize)
        .background(Theme.Today.paper.ignoresSafeArea())
        .tint(Theme.Today.moss)
        .toolbar(.hidden, for: .navigationBar)
        .sheet(isPresented: $showExplainer) {
            AccountsExplainerSheet()
        }
    }
}

#Preview {
    NavigationStack {
        WelcomeView(model: AuthModel())
    }
    .environment(Preferences())
}
