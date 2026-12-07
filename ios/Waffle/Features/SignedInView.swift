import SwiftUI

/// The signed-in account. Shows what the session actually is (account, PDS,
/// expiry) instead of asking the user to copy an internal id anywhere.
struct SignedInView: View {
    let session: StoredSession
    let isBusy: Bool
    let signOut: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Signed in")
                .font(.title3.weight(.semibold))

            VStack(alignment: .leading, spacing: 4) {
                Text("Account")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Text(session.did)
                    .font(.footnote.monospaced())
                    .textSelection(.enabled)
            }

            VStack(alignment: .leading, spacing: 4) {
                Text("PDS")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Text(URL(string: session.pdsURL)?.host() ?? session.pdsURL)
                    .font(.footnote)
            }

            VStack(alignment: .leading, spacing: 4) {
                Text("Session")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                Text("Expires \(session.expiresAt.formatted(date: .omitted, time: .shortened))")
                    .font(.footnote)
            }

            Button(role: .destructive, action: signOut) {
                Text("Sign out")
            }
            .buttonStyle(.bordered)
            .disabled(isBusy)
        }
    }
}
