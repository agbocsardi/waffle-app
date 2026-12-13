import SwiftUI

/// Invite by handle. The account rules arrive with the core conversations API,
/// so the button waits (`design/ui-build.md` screen 6).
struct InviteSheet: View {
    @Environment(\.dismiss) private var dismiss
    @State private var handle = ""

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    HStack(spacing: 2) {
                        Text("@").foregroundStyle(Theme.Today.sub)
                        TextField("handle", text: $handle)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.URL)
                    }
                    Button {
                        // Invites need the core's account and conversation work.
                    } label: {
                        Text("Send invite").frame(maxWidth: .infinity)
                    }
                    .disabled(true)
                } header: {
                    Text("Invite by handle")
                } footer: {
                    Text("Invites aren’t available yet.")
                }
            }
            .scrollContentBackground(.hidden)
            .background(Theme.Today.paper)
            .navigationTitle("Invite by handle")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                }
            }
        }
        .presentationDetents([.medium])
    }
}

#Preview {
    Color.clear.sheet(isPresented: .constant(true)) {
        InviteSheet()
    }
}
