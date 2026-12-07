import SwiftUI
import WaffleCore

struct ContentView: View {
    @State private var model = AuthModel()

    var body: some View {
        VStack(alignment: .leading, spacing: 28) {
            Text("Wednesday Waffle · core \(MobileVersion())")
                .font(.footnote)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("core-version")

            if let session = model.session {
                SignedInView(session: session, isBusy: model.isBusy) {
                    Task { await model.signOut() }
                }
            } else if model.hasLoaded {
                SignInView(model: model)
            }

            Spacer(minLength: 0)
        }
        .padding(24)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        .task { await model.load() }
    }
}

#Preview {
    ContentView()
}
