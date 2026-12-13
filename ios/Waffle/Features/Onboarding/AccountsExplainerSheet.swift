import SwiftUI

/// "How accounts work": four plain points, reachable from every onboarding step
/// (`design/sketches/welcome.html`).
struct AccountsExplainerSheet: View {
    @Environment(\.dismiss) private var dismiss

    private static let points: [(title: String, detail: String)] = [
        ("One account, many apps", "Same kind of account as Bluesky. Got one? You're set."),
        ("You choose where it lives", "Eurosky, Bluesky or another provider keeps it. Move any time."),
        ("Your videos stay yours", "Stored in your account. Only the conversation can watch them."),
        ("No separate Sippy account", "Sign in with your provider. Sippy doesn’t run an account server."),
    ]

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("How accounts work")
                .font(.title3.weight(.bold))

            VStack(alignment: .leading, spacing: 0) {
                ForEach(Array(Self.points.enumerated()), id: \.offset) { index, point in
                    HStack(alignment: .top, spacing: 12) {
                        Text("\(index + 1)")
                            .font(.footnote.weight(.bold))
                            .foregroundStyle(Theme.Today.onHoney)
                            .frame(width: 26, height: 26)
                            .background(Theme.Today.honey, in: .circle)

                        VStack(alignment: .leading, spacing: 2) {
                            Text(point.title).font(.subheadline.weight(.semibold))
                            Text(point.detail)
                                .font(.footnote)
                                .foregroundStyle(Theme.Today.sub)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .padding(.vertical, 12)

                    if index < Self.points.count - 1 {
                        Divider().background(Theme.Today.rule)
                    }
                }
            }
            .padding(.top, 10)

            Spacer(minLength: 12)

            Button {
                dismiss()
            } label: {
                Text("Got it")
                    .font(.system(size: 16, weight: .semibold))
                    .frame(maxWidth: .infinity)
                    .frame(height: 50)
            }
            .buttonStyle(WaffleButtonStyle(kind: .today))
        }
        .padding(20)
        .background(Theme.Today.paper)
        .presentationDetents([.medium, .large])
    }
}

#Preview {
    Color.clear.sheet(isPresented: .constant(true)) {
        AccountsExplainerSheet()
    }
}
