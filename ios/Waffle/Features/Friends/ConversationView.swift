import SwiftUI

/// A conversation, newest round first: theirs and mine, or everyone's for a
/// group. Rewatch only; recording happens on Today.
struct ConversationView: View {
    let conversation: Conversation
    /// Handed down so a Send can land on Today, whichever tab recorded it.
    @Binding var tab: AppTab
    @Environment(SampleStore.self) private var store
    @State private var presentation: MediaPresentation?

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                header
                ForEach(store.rounds(for: conversation)) { round in
                    roundSection(round)
                }
            }
            .padding(.bottom, 24)
        }
        .background(Theme.paper)
        .navigationTitle(conversation.title)
        .navigationBarTitleDisplayMode(.inline)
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
        if round.start == store.currentRoundStart(for: conversation) {
            return "This week"
        }
        return round.start.formatted(.dateTime.day().month(.wide))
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
            } else if isOpenRound(round) {
                yourTurnTile
            }
        }
        .padding(.horizontal, 20)
    }

    private func groupRow(_ round: Round) -> some View {
        ScrollView(.horizontal, showsIndicators: false) {
            HStack(spacing: 10) {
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
                if isOpenRound(round), round.waffles.allSatisfy({ $0.author.id != store.me.id }) {
                    yourTurnTile
                        .frame(width: 100, height: 140)
                }
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 2)
        }
    }

    /// The current round, on a day I still owe a waffle.
    private func isOpenRound(_ round: Round) -> Bool {
        store.isDueToday(conversation) && round.start == store.currentRoundStart(for: conversation)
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
