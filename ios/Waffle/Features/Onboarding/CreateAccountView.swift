import SwiftUI

/// Where a new account can live. Both sign-up pages are constants here, so a
/// provider change is one edit (`design/ui-build.md` screen 3).
enum AccountProvider: String, CaseIterable, Identifiable {
    static let euroskySignUpURL = URL(string: "https://portal.eurosky.tech/create-account")!
    static let blueskySignUpURL = URL(string: "https://bsky.app")!

    case eurosky
    case bluesky

    var id: String { rawValue }

    var name: String {
        switch self {
        case .eurosky: "Eurosky"
        case .bluesky: "Bluesky"
        }
    }

    var note: String {
        switch self {
        case .eurosky: "Hosted in Europe"
        case .bluesky: "The largest provider"
        }
    }

    /// The provider's tile colour.
    var colorHex: UInt32 {
        switch self {
        case .eurosky: 0x2F4FA2
        case .bluesky: 0x3B82D6
        }
    }

    var signUpURL: URL {
        switch self {
        case .eurosky: Self.euroskySignUpURL
        case .bluesky: Self.blueskySignUpURL
        }
    }
}

/// Create an account: pick where it lives, then finish in the browser.
struct CreateAccountView: View {
    @Bindable var model: AuthModel
    @Environment(\.openURL) private var openURL
    @State private var showExplainer = false

    var body: some View {
        ZStack {
            Theme.paper.ignoresSafeArea()
            ScrollView {
                VStack(alignment: .leading, spacing: 0) {
                    Text("Create an account")
                        .font(.system(size: 26, weight: .bold))
                    Text("Pick where your account lives. It works in Waffle, Bluesky and other apps, and you can move it later.")
                        .font(.callout)
                        .foregroundStyle(Theme.sub)
                        .padding(.top, 8)

                    VStack(spacing: 10) {
                        ForEach(AccountProvider.allCases) { provider in
                            Button {
                                openURL(provider.signUpURL)
                            } label: {
                                ProviderRow(provider: provider)
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    .padding(.top, 20)

                    HStack(spacing: 4) {
                        Text("Already have one somewhere else?")
                            .foregroundStyle(Theme.sub)
                        NavigationLink("Sign in") {
                            SignInView(model: model)
                        }
                        .fontWeight(.semibold)
                        .tint(Theme.ink)
                    }
                    .font(.footnote)
                    .padding(.top, 14)

                    Button("How accounts work") { showExplainer = true }
                        .font(.footnote.weight(.semibold))
                        .tint(Theme.ink)
                        .frame(maxWidth: .infinity)
                        .padding(.top, 40)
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
}

private struct ProviderRow: View {
    let provider: AccountProvider

    var body: some View {
        HStack(spacing: 12) {
            Text(provider.name.prefix(1))
                .font(.callout.weight(.bold))
                .foregroundStyle(.white)
                .frame(width: 40, height: 40)
                .background(Color(hex: provider.colorHex), in: .rect(cornerRadius: 11))

            VStack(alignment: .leading, spacing: 2) {
                Text(provider.name).font(.subheadline.weight(.semibold))
                Text(provider.note).font(.caption).foregroundStyle(Theme.sub)
            }

            Spacer(minLength: 8)

            Image(systemName: "arrow.up.forward.app")
                .foregroundStyle(Theme.sub)
        }
        .padding(14)
        .background(Theme.card, in: .rect(cornerRadius: 16))
        .overlay {
            RoundedRectangle(cornerRadius: 16).strokeBorder(Theme.line, lineWidth: 1)
        }
        .contentShape(.rect)
    }
}

#Preview {
    NavigationStack {
        CreateAccountView(model: AuthModel())
    }
}
