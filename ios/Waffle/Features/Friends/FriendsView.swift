import SwiftUI

/// Friends: the archive, one row per conversation (`design/sketches/archive-and-android.html`).
struct FriendsView: View {
    /// Handed down so a Send from a conversation can land on Today.
    @Binding var tab: AppTab
    @Environment(WaffleStore.self) private var store
    @State private var showInvite = false
    @State private var openedConversation: Conversation?

    var body: some View {
        NavigationStack {
            List {
                if let error = store.friendsError {
                    failure(error)
                } else if store.conversations.isEmpty {
                    if let error = store.todayError {
                        VStack(alignment: .leading, spacing: 8) {
                            Text(error)
                            Button("Try again") { Task { await store.retry() } }
                        }
                        .listRowBackground(Theme.Today.raised)
                    } else if store.today != nil {
                        ContentUnavailableView("No conversations yet", systemImage: "person.2",
                            description: Text("Your weekly check-ins with friends will appear here."))
                            .listRowBackground(Theme.Today.paper)
                            .listRowSeparator(.hidden)
                    } else {
                        ProgressView("Loading friends…").listRowBackground(Theme.Today.paper)
                    }
                }
                ForEach(store.conversations) { conversation in
                    NavigationLink {
                        ConversationView(conversation: conversation, tab: $tab)
                    } label: {
                        row(for: conversation)
                    }
                    .listRowBackground(Theme.Today.paper)
                    // Read ahead of the tap, so the conversation opens full.
                    .task { await store.prefetchDetail(conversation.id) }
                }
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Theme.Today.paper)
            .navigationTitle("Friends")
            .navigationDestination(item: $openedConversation) { conversation in
                ConversationView(conversation: conversation, tab: $tab)
            }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        showInvite = true
                    } label: {
                        Image(systemName: "plus")
                    }
                    .accessibilityLabel("Invite someone")
                }
            }
        }
        .sheet(isPresented: $showInvite) {
            InviteSheet { conversation in
                openedConversation = conversation
            }
        }
    }

    /// A line above the rows, not an alert: the Friends we already had stay, and
    /// Retry is offered only when there is nothing else on screen.
    @ViewBuilder
    private func failure(_ message: String) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(message)
                .font(.caption)
                .foregroundStyle(Theme.Today.sub)
            if store.conversations.isEmpty {
                Button("Try again") {
                    Task { await store.retryFriends() }
                }
                .font(.subheadline.weight(.semibold))
                .buttonStyle(.bordered)
                .buttonBorderShape(.capsule)
                .foregroundStyle(Theme.Today.moss)
            }
        }
        .padding(.vertical, 2)
        .listRowBackground(Theme.Today.paper)
    }

    private func row(for conversation: Conversation) -> some View {
        HStack(spacing: 12) {
            ConversationAvatar(conversation: conversation)
            VStack(alignment: .leading, spacing: 2) {
                Text(conversation.title)
                    .foregroundStyle(Theme.Today.ink)
                    .font(.subheadline.weight(.semibold))
                Text(store.archiveSubtitle(for: conversation))
                    .font(.caption)
                    .foregroundStyle(Theme.Today.sub)
                    .lineLimit(1)
            }
            Spacer(minLength: 8)
            if let latest = conversation.latest {
                VideoThumbnail(url: latest.fileURL)
                    .frame(width: 34, height: 46)
                    .clipShape(.rect(cornerRadius: 9))
            }
        }
        .padding(.vertical, 2)
    }
}
