import SwiftUI

/// First run: the logo, one line, and the two ways in (`design/sketches/welcome.html`).
struct WelcomeView: View {
    @Bindable var model: AuthModel
    @State private var showExplainer = false

    var body: some View {
        ZStack {
            Theme.paper.ignoresSafeArea()
            VStack(spacing: 0) {
                Spacer(minLength: 24)
                MosaicLogo()
                Text("Waffle")
                    .font(.system(size: 34, weight: .heavy))
                    .tracking(-0.5)
                    .padding(.top, 26)
                Text("A short video for each friend, once a week.")
                    .font(.callout)
                    .foregroundStyle(Theme.sub)
                    .multilineTextAlignment(.center)
                    .padding(.horizontal, 34)
                    .padding(.top, 8)
                Spacer(minLength: 24)
                VStack(spacing: 10) {
                    NavigationLink {
                        SignInView(model: model)
                    } label: {
                        Text("Sign in")
                            .font(.system(size: 16, weight: .semibold))
                            .frame(maxWidth: .infinity)
                            .frame(height: 50)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .primary))

                    NavigationLink {
                        CreateAccountView(model: model)
                    } label: {
                        Text("Create an account")
                            .font(.system(size: 16, weight: .semibold))
                            .frame(maxWidth: .infinity)
                            .frame(height: 50)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .secondary))

                    Button("How accounts work") { showExplainer = true }
                        .font(.footnote.weight(.semibold))
                        .foregroundStyle(Theme.ink)
                        .padding(.top, 4)
                }
                .padding(.horizontal, 20)
                .padding(.bottom, 24)
            }
        }
        .toolbar(.hidden, for: .navigationBar)
        .sheet(isPresented: $showExplainer) {
            AccountsExplainerSheet()
        }
    }
}

/// The 3x3 mosaic: honey tiles with three clip frames mixed in.
private struct MosaicLogo: View {
    private enum Tile {
        case honey
        case pale
        case clip(String)
    }

    private let tiles: [Tile] = [
        .pale, .clip("anna"), .honey,
        .honey, .pale, .clip("leo"),
        .clip("mia"), .honey, .pale,
    ]

    var body: some View {
        Grid(horizontalSpacing: 8, verticalSpacing: 8) {
            ForEach(0..<3, id: \.self) { row in
                GridRow {
                    ForEach(0..<3, id: \.self) { column in
                        tile(tiles[row * 3 + column])
                            .frame(width: 58, height: 58)
                            .clipShape(.rect(cornerRadius: 16))
                    }
                }
            }
        }
        .accessibilityHidden(true)
    }

    @ViewBuilder
    private func tile(_ tile: Tile) -> some View {
        switch tile {
        case .honey:
            Rectangle().fill(Theme.honey)
        case .pale:
            Rectangle().fill(Theme.honeySoft)
        case .clip(let name):
            VideoThumbnail(url: MediaClip.demoClip(named: name))
        }
    }
}

#Preview {
    NavigationStack {
        WelcomeView(model: AuthModel())
    }
    .environment(Preferences())
}
