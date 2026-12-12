import SwiftUI
import UIKit

/// What the After sheet can do next. The player owns the dismissal, so the
/// sheet only says which one it wants.
enum PlayerAfterAction: Equatable {
    case close
    case record(Conversation)
    case next([Waffle])
}

/// After: the notes just typed, copyable and shareable, the next conversation
/// waiting, and the chance to reply. Nothing here autoplays, and the notes go
/// when the player closes (`design/sketches/main-loop.html`, "After").
///
/// The sheet is only as tall as what it holds: there is no notes section at all
/// when nothing was typed.
struct AfterSheet: View {
    let waffles: [Waffle]
    let notes: [PlayerModel.Note]
    var onChoice: (PlayerAfterAction) -> Void

    @Environment(WaffleStore.self) private var store
    @State private var copied = false
    /// The next conversation would not load; said in the sheet, not swallowed.
    @State private var status: String?
    @State private var contentHeight: CGFloat = 0

    private var conversation: Conversation? {
        waffles.first.flatMap { store.conversation(id: $0.conversationID) }
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                // The watch update may still be committing. Next is another
                // conversation, never the sitting whose sheet this is.
                if let next = store.today?.newWaffles.first(where: {
                    $0.conversationID != waffles.first?.conversationID
                }) {
                    nextChip(next)
                        .padding(.bottom, 14)
                }
                if !notes.isEmpty {
                    Text(title)
                        .font(.title3.weight(.semibold))
                        .foregroundStyle(Theme.ink)
                    noteCard
                        .padding(.top, 10)
                    actions
                        .padding(.top, 12)
                }
                if let status {
                    Text(status)
                        .font(.caption)
                        .foregroundStyle(Theme.sub)
                        .padding(.top, 8)
                }
                if isMyTurn {
                    if !notes.isEmpty {
                        Divider()
                            .overlay(Theme.line)
                            .padding(.vertical, 18)
                    }
                    recordButton
                }
            }
            .padding(.horizontal, 20)
            .padding(.top, 20)
            .padding(.bottom, 24)
            .onGeometryChange(for: CGFloat.self) { proxy in
                proxy.size.height
            } action: { height in
                contentHeight = height
            }
        }
        .scrollBounceBehavior(.basedOnSize)
        .background(Theme.paper)
        // Only as tall as what it holds: the sheet adds the home-indicator inset
        // below this, so nothing is left empty under the buttons.
        .presentationDetents([.height(detentHeight)])
        .presentationDragIndicator(.visible)
        .presentationBackground(Theme.paper)
    }

    private var detentHeight: CGFloat {
        guard contentHeight > 0 else { return 200 }
        return min(contentHeight, 620)
    }

    // MARK: - Pieces

    private func nextChip(_ waffle: Waffle) -> some View {
        Button {
            Task {
                guard let unseen = await store.unseen(in: waffle.conversationID) else {
                    status = "Couldn't load the next one."
                    return
                }
                status = nil
                onChoice(.next(unseen))
            }
        } label: {
            HStack(spacing: 8) {
                VideoThumbnail(url: waffle.fileURL)
                    .frame(width: 22, height: 30)
                    .clipShape(.rect(cornerRadius: 6))
                Text(nextLabel(waffle))
                    .font(.system(size: 12.5, weight: .semibold))
                Image(systemName: "chevron.right")
                    .font(.system(size: 10, weight: .semibold))
                    .opacity(0.6)
            }
            .padding(.leading, 5)
            .padding(.trailing, 12)
            .padding(.vertical, 5)
        }
        .buttonStyle(WaffleButtonStyle(kind: .card, cornerRadius: 20))
    }

    private var title: String {
        guard let conversation else { return "Your notes" }
        return conversation.kind == .direct ? "Your notes for \(conversation.title)" : "Your notes"
    }

    private var noteCard: some View {
        VStack(alignment: .leading, spacing: 4) {
            ForEach(notes) { note in
                (
                    Text(Formats.duration(note.seconds))
                        .font(.system(size: 12))
                        .foregroundStyle(Theme.sub)
                    + Text("  " + note.text)
                        .font(.system(size: 14))
                        .foregroundStyle(Theme.ink)
                )
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .background(Theme.card, in: .rect(cornerRadius: 16))
        .overlay {
            RoundedRectangle(cornerRadius: 16).strokeBorder(Theme.line)
        }
    }

    private var actions: some View {
        HStack(spacing: 8) {
            Button(action: copy) {
                HStack(spacing: 7) {
                    Image(systemName: copied ? "checkmark" : "doc.on.doc")
                    Text(copied ? "Copied" : "Copy")
                }
                .font(.system(size: 15, weight: .semibold))
                .frame(maxWidth: .infinity)
                .frame(height: 46)
            }
            .buttonStyle(WaffleButtonStyle(kind: .primary))

            ShareLink(item: plainText) {
                Image(systemName: "square.and.arrow.up")
                    .font(.system(size: 16, weight: .semibold))
                    .frame(width: 46, height: 46)
            }
            .buttonStyle(WaffleButtonStyle(kind: .secondary))
            .accessibilityLabel("Share notes")
        }
    }

    private var recordButton: some View {
        Button {
            guard let conversation else { return }
            onChoice(.record(conversation))
        } label: {
            HStack(spacing: 7) {
                Circle().fill(.white).frame(width: 9, height: 9)
                Text("Record yours for \(conversation?.title ?? "")")
                    .font(.system(size: 15, weight: .semibold))
            }
            .frame(maxWidth: .infinity)
            .frame(height: 46)
        }
        .buttonStyle(WaffleButtonStyle(kind: .record))
    }

    // MARK: - Text

    /// Notes from one person need no prefix; a group's do.
    private var severalSenders: Bool {
        Set(notes.map(\.sender)).count > 1
    }

    private var plainText: String {
        notes.map { $0.line(prefixSender: severalSenders) }.joined(separator: "\n")
    }

    private var isMyTurn: Bool {
        guard let conversation else { return false }
        return store.today?.yourTurn.contains { $0.id == conversation.id } ?? false
    }

    private func nextLabel(_ waffle: Waffle) -> String {
        guard let conversation = store.conversation(id: waffle.conversationID),
              conversation.kind == .group else {
            return "Next · \(waffle.author.name)"
        }
        return "Next · \(waffle.author.name), \(conversation.title)"
    }

    private func copy() {
        UIPasteboard.general.string = plainText
        copied = true
        Task {
            try? await Task.sleep(for: .seconds(1.5))
            copied = false
        }
    }
}
