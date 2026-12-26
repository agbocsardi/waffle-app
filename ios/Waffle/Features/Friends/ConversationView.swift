import SwiftUI

/// A conversation, newest round first: theirs and mine, or everyone's for a
/// group. Rewatch only; recording happens on Today.
struct ConversationView: View {
    let conversation: Conversation
    /// Handed down so a Send can land on Today, whichever tab recorded it.
    @Binding var tab: AppTab
    @Environment(WaffleStore.self) private var store
    /// Why the rounds are the ones already on screen, said where the screen has
    /// room for it instead of emptying them.
    @State private var status: String?
    @State private var presentation: MediaPresentation?

    var body: some View {
        ScrollView {
            // Lazy: a long friendship has a year of rounds, and each tile
            // loads a frame.
            LazyVStack(alignment: .leading, spacing: 0) {
                header
                if let status {
                    Text(status)
                        .font(.caption)
                        .foregroundStyle(Theme.sub)
                        .padding(.top, 8)
                }
                ForEach(rounds) { round in
                    roundSection(round)
                }
            }
            .padding(.bottom, 24)
        }
        .background(Theme.paper)
        .navigationTitle(conversation.title)
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                ShareLink(item: conversation.id) {
                    Image(systemName: "square.and.arrow.up")
                }
                .accessibilityLabel("Share invite")
            }
        }
        .task(id: conversation.id) {
            guard await store.refreshDetail(conversation.id) else {
                status = store.details[conversation.id] == nil
                    ? "Couldn't load this conversation."
                    : "Couldn't refresh. Showing what we had."
                return
            }
            status = nil
        }
        .fullScreenCover(item: $presentation) { presented in
            switch presented {
            case .player(let waffles):
                PlayerView(waffles: waffles)
            case .record(let conversation):
                // Send drops the cover and returns to Today, where it lands.
                RecordView(conversation: conversation, onSent: {
                    presentation = nil
                    tab = .today
                })
            }
        }
    }

    /// What the store last read, drawn at once; the task above refreshes it.
    private var rounds: [Round] {
        store.details[conversation.id]?.rounds ?? []
    }

    private var header: some View {
        VStack(spacing: 6) {
            ConversationAvatar(conversation: conversation, size: 52)
            Text(conversation.title)
                .font(.headline)
            Text(scheduleLine)
                .font(.footnote)
                .foregroundStyle(Theme.sub)
                .multilineTextAlignment(.center)
        }
        .frame(maxWidth: .infinity)
        .padding(.horizontal, 20)
        .padding(.top, 8)
    }

    private var scheduleLine: String {
        let base = "Every \(store.scheduleName(for: conversation))"
        guard conversation.kind == .direct,
              let peer = conversation.members.first,
              let time = store.localTimeText(for: peer) else { return base }
        return "\(base) · \(time) in \(store.placeName(for: peer))"
    }

    private func roundSection(_ round: Round) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(roundLabel(round))
                .font(.caption.weight(.semibold))
                .textCase(.uppercase)
                .tracking(0.7)
                .foregroundStyle(Theme.sub)
                .padding(.horizontal, 20)
                .padding(.top, 18)

            switch conversation.kind {
            case .direct:
                directRow(round)
            case .group:
                groupRow(round)
            }
        }
    }

    private func roundLabel(_ round: Round) -> String {
        round.current ? "This week" : round.start.formatted(.dateTime.day().month(.wide))
    }

    @ViewBuilder
    private func directRow(_ round: Round) -> some View {
        HStack(spacing: 10) {
            if let theirs = round.waffles.first(where: { $0.author.id != store.me.id }) {
                Button {
                    presentation = .player([theirs])
                } label: {
                    WaffleTile(waffle: theirs)
                        .frame(height: 150)
                }
                .buttonStyle(.plain)
            } else {
                waitingTile
            }

            if let mine = round.waffles.first(where: { $0.author.id == store.me.id }) {
                Button {
                    presentation = .player([mine])
                } label: {
                    WaffleTile(waffle: mine, label: "You")
                        .frame(height: 150)
                }
                .buttonStyle(.plain)
            } else if round.myTurnPending {
                yourTurnTile
            }
        }
        .padding(.horizontal, 20)
    }

    private func groupRow(_ round: Round) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            LazyHStack(spacing: 10) {
                ForEach(round.waffles) { waffle in
                    Button {
                        presentation = .player([waffle])
                    } label: {
                        WaffleTile(
                            waffle: waffle,
                            label: waffle.author.id == store.me.id ? "You" : nil
                        )
                        .frame(width: 100, height: 140)
                    }
                    .buttonStyle(.plain)
                }
                if round.myTurnPending {
                    yourTurnTile
                        .frame(width: 100, height: 140)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 2)
        }
    }

    private var waitingTile: some View {
        RoundedRectangle(cornerRadius: 18)
            .fill(Theme.line.opacity(0.5))
            .frame(maxWidth: .infinity)
            .frame(height: 150)
            .overlay {
                Text("Not yet")
                    .font(.footnote)
                    .foregroundStyle(Theme.sub)
            }
    }

    private var yourTurnTile: some View {
        Button {
            presentation = .record(conversation)
        } label: {
            VStack(spacing: 8) {
                Circle().fill(Theme.rec).frame(width: 12, height: 12)
                Text("Your turn")
                    .font(.footnote)
                    .foregroundStyle(Theme.sub)
            }
            .frame(maxWidth: .infinity)
            .frame(height: 150)
            .overlay {
                RoundedRectangle(cornerRadius: 18)
                    .strokeBorder(Theme.line, style: StrokeStyle(lineWidth: 1.5, dash: [5, 4]))
            }
        }
        .buttonStyle(.plain)
    }
}
