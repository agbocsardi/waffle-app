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
struct AfterSheet: View {
    let waffles: [Waffle]
    let notes: [PlayerModel.Note]
    var onChoice: (PlayerAfterAction) -> Void

    @Environment(WaffleStore.self) private var store
    @State private var copied = false
    /// The next conversation would not load; said in the sheet, not swallowed.
    @State private var status: String?

    private var conversation: Conversation? {
        waffles.first.flatMap { store.conversation(id: $0.conversationID) }
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 0) {
                if let next = store.today?.newWaffles.first {
                    nextChip(next)
                        .padding(.top, 4)
                        .padding(.bottom, 14)
                }
                Text(title)
                    .font(.title3.weight(.semibold))
                    .foregroundStyle(Theme.ink)
                noteCard
                    .padding(.top, 10)
                if let status {
                    Text(status)
                        .font(.caption)
                        .foregroundStyle(Theme.sub)
                        .padding(.top, 8)
                }
                actions
                    .padding(.top, 12)
                if isMyTurn {
                    Divider()
                        .overlay(Theme.line)
                        .padding(.vertical, 18)
                    recordButton
                }
            }
            .padding(.horizontal, 20)
            .padding(.top, 8)
            .padding(.bottom, 28)
        }
        .background(Theme.paper)
        .presentationDetents([.medium, .large])
        .presentationDragIndicator(.visible)
        .presentationBackground(Theme.paper)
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
                    .foregroundStyle(Theme.ink)
                Image(systemName: "chevron.right")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(Theme.sub)
            }
            .padding(.leading, 5)
            .padding(.trailing, 12)
            .padding(.vertical, 5)
            .background(Theme.card, in: .capsule)
            .overlay {
                Capsule().strokeBorder(Theme.line)
            }
        }
        .buttonStyle(.plain)
    }

    private var title: String {
        guard let conversation else { return "Your notes" }
        return conversation.kind == .direct ? "Your notes for \(conversation.title)" : "Your notes"
    }

    private var noteCard: some View {
        VStack(alignment: .leading, spacing: 4) {
            if notes.isEmpty {
                Text("No notes this time.")
                    .font(.callout)
                    .foregroundStyle(Theme.sub)
            } else {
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
            .buttonStyle(.borderedProminent)
            .buttonBorderShape(.capsule)
            .tint(Theme.ink)
            .disabled(notes.isEmpty)

            ShareLink(item: plainText) {
                Image(systemName: "square.and.arrow.up")
                    .font(.system(size: 16, weight: .semibold))
                    .foregroundStyle(Theme.ink)
                    .frame(width: 46, height: 46)
                    .background(Theme.line.opacity(0.7), in: .circle)
            }
            .disabled(notes.isEmpty)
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
        .buttonStyle(.borderedProminent)
        .buttonBorderShape(.roundedRectangle(radius: 23))
        .tint(Theme.rec)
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
