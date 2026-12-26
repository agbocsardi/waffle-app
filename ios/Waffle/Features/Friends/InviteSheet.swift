import SwiftUI

/// Invite: start a 1:1 by handle/DID or accept a shared conversation link.
/// Errors stay inline and verbatim; success dismisses and opens the core's
/// conversation.
struct InviteSheet: View {
    var onOpened: (Conversation) -> Void = { _ in }

    @Environment(\.dismiss) private var dismiss
    @Environment(WaffleStore.self) private var store
    @State private var handle = ""
    @State private var inviteLink = ""
    @State private var isStarting = false
    @State private var isAccepting = false
    @State private var startError: String?
    @State private var acceptError: String?

    private var isBusy: Bool { isStarting || isAccepting }
    private var trimmedHandle: String? { ConversationInviteInput.handleOrDID(handle) }
    private var trimmedLink: String? { ConversationInviteInput.conversationURI(inviteLink) }

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    HStack(spacing: 2) {
                        Text("@").foregroundStyle(Theme.Today.sub)
                        TextField("handle or DID", text: $handle)
                            .textInputAutocapitalization(.never)
                            .autocorrectionDisabled()
                            .keyboardType(.URL)
                            .submitLabel(.go)
                            .disabled(isBusy)
                            .onSubmit { Task { await startConversation() } }
                    }
                    Button {
                        Task { await startConversation() }
                    } label: {
                        HStack(spacing: 8) {
                            if isStarting { ProgressView().controlSize(.small) }
                            Text(isStarting ? "Starting…" : "Start conversation")
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .disabled(isBusy || trimmedHandle == nil)
                    if let startError {
                        Text(startError)
                            .font(.footnote)
                            .foregroundStyle(Theme.Today.sub)
                    }
                } header: {
                    Text("Start a conversation")
                } footer: {
                    Text("Starts a one-to-one conversation with this handle or DID, or opens the one you already have.")
                }

                Section {
                    TextField("at://… conversation invite", text: $inviteLink, axis: .vertical)
                        .lineLimit(1...3)
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .keyboardType(.URL)
                        .disabled(isBusy)
                    Button {
                        Task { await acceptInvitation() }
                    } label: {
                        HStack(spacing: 8) {
                            if isAccepting { ProgressView().controlSize(.small) }
                            Text(isAccepting ? "Accepting…" : "Accept invitation")
                        }
                        .frame(maxWidth: .infinity)
                    }
                    .disabled(isBusy || trimmedLink == nil)
                    if let acceptError {
                        Text(acceptError)
                            .font(.footnote)
                            .foregroundStyle(Theme.Today.sub)
                    }
                } header: {
                    Text("Accept an invitation")
                } footer: {
                    Text("Paste the conversation link someone shared with you. It has to be a conversation you were invited to.")
                }
            }
            .scrollContentBackground(.hidden)
            .background(Theme.Today.paper)
            .navigationTitle("Invite")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { dismiss() }
                        .disabled(isBusy)
                }
            }
        }
        .presentationDetents([.medium, .large])
    }

    private func startConversation() async {
        guard !isBusy else { return }
        startError = nil
        isStarting = true
        defer { isStarting = false }
        switch await store.startDirect(handleOrDID: handle) {
        case .opened(let conversation):
            handle = ""
            onOpened(conversation)
            dismiss()
        case .failed(let message):
            startError = message
        }
    }

    private func acceptInvitation() async {
        guard !isBusy else { return }
        acceptError = nil
        isAccepting = true
        defer { isAccepting = false }
        switch await store.acceptInvitation(inviteLink) {
        case .opened(let conversation):
            inviteLink = ""
            onOpened(conversation)
            dismiss()
        case .failed(let message):
            acceptError = message
        }
    }
}

#Preview {
    Color.clear.sheet(isPresented: .constant(true)) {
        InviteSheet()
            .environment(WaffleStore(preferences: Preferences()))
    }
}
