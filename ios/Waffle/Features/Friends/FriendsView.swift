import SwiftUI

/// Friends: the archive, one row per conversation (`design/sketches/archive-and-android.html`).
struct FriendsView: View {
    /// Handed down so a Send from a conversation can land on Today.
    @Binding var tab: AppTab
    @Environment(SampleStore.self) private var store
    @State private var showInvite = false

    var body: some View {
        NavigationStack {
            List {
                ForEach(store.conversations) { conversation in
                    NavigationLink {
                        ConversationView(conversation: conversation, tab: $tab)
                    } label: {
                        row(for: conversation)
                    }
                    .listRowBackground(Theme.paper)
                }
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Theme.paper)
            .navigationTitle("Friends")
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
            InviteSheet()
        }
    }

    private func row(for conversation: Conversation) -> some View {
        HStack(spacing: 12) {
            ConversationAvatar(conversation: conversation)
            VStack(alignment: .leading, spacing: 2) {
                Text(conversation.title)
                    .font(.subheadline.weight(.semibold))
                Text(store.archiveSubtitle(for: conversation))
                    .font(.caption)
                    .foregroundStyle(Theme.sub)
                    .lineLimit(1)
            }
            Spacer(minLength: 8)
            if let latest = store.latestWaffle(in: conversation) {
                VideoThumbnail(url: latest.fileURL)
                    .frame(width: 34, height: 46)
                    .clipShape(.rect(cornerRadius: 9))
            }
        }
        .padding(.vertical, 2)
    }
}
