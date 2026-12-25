import AVFoundation
import SwiftUI
import UIKit

/// Watching: full screen, plays on open, no system controls. Tapping the middle
/// pauses, the right third goes to the next waffle, the left third back. Notes
/// typed here are stamped with the moment typing began
/// (`design/sketches/main-loop.html`, "Watching").
struct PlayerView: View {
    let waffles: [Waffle]

    @Environment(WaffleStore.self) private var store
    @Environment(Preferences.self) private var preferences
    @Environment(\.dismiss) private var dismiss

    @State private var model: PlayerModel?
    @State private var showAfter = false
    @State private var afterChoice = PlayerAfterAction.close
    @State private var recording: Conversation?
    @State private var copied = false
    @FocusState private var typing: Bool

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            // The cover's first frames come before the model: the first
            // waffle's still, so the screen opens on the video, not on black.
            if model == nil, let first = waffles.first,
               let still = ThumbnailCache.shared.cached(first.fileURL) {
                GeometryReader { proxy in
                    Image(uiImage: still)
                        .resizable()
                        .scaledToFill()
                        .frame(width: proxy.size.width, height: proxy.size.height)
                        .clipped()
                }
                .ignoresSafeArea()
            }

            if let model {
                video(model)
                PlayerPoster(model: model)
                VideoShade()
                if model.isLoadingRemote {
                    ProgressView("Decrypting…")
                        .tint(.white)
                        .foregroundStyle(.white)
                        .font(.footnote)
                } else if let error = model.playbackError {
                    VStack(spacing: 12) {
                        Text(error)
                            .font(.callout)
                            .foregroundStyle(.white.opacity(0.9))
                            .multilineTextAlignment(.center)
                        Button("Try again") {
                            model.retryCurrent()
                        }
                        .buttonStyle(WaffleButtonStyle(kind: .secondary))
                        .environment(\.colorScheme, .dark)
                    }
                    .padding(.horizontal, 32)
                }
                overlay(model)
            }

            if showAfter {
                Color.black.opacity(0.45)
                    .ignoresSafeArea()
                    .allowsHitTesting(false)
            }
        }
        .statusBarHidden()
        .task {
            guard model == nil else { return }
            model = PlayerModel(waffles: waffles, store: store)
        }
        .onDisappear { model?.stop() }
        .onChange(of: model?.hasReachedEnd) { _, ended in
            guard ended == true, let model else { return }
            // A line typed but not sent when the last waffle ends is a note too.
            model.submitNote()
            // The sheet is about the notes, not about typing more of them.
            typing = false
            endSitting(model)
        }
        .sheet(isPresented: $showAfter, onDismiss: afterDismissed) {
            if let model {
                AfterSheet(waffles: model.waffles, notes: model.notes) { choice in
                    afterChoice = choice
                    showAfter = false
                }
            }
        }
        .fullScreenCover(item: $recording) { conversation in
            RecordView(conversation: conversation, onSent: { dismiss() })
        }
    }

    // MARK: - Video

    private func video(_ model: PlayerModel) -> some View {
        GeometryReader { proxy in
            PlayerSurface(player: model.player, fills: model.isPortrait)
                .contentShape(Rectangle())
                .onTapGesture(coordinateSpace: .local) { location in
                    let third = proxy.size.width / 3
                    if location.x < third {
                        // Moving on hands the field's line to the notes first.
                        model.previous()
                        typing = false
                    } else if location.x > third * 2 {
                        model.next()
                        typing = false
                    } else {
                        typing = false
                        model.togglePlayback()
                    }
                }
        }
        .ignoresSafeArea()
    }

    private func overlay(_ model: PlayerModel) -> some View {
        VStack(spacing: 0) {
            segments(model)
            header(model)
                .padding(.top, 10)
            Spacer(minLength: 0)
            notesColumn(model)
        }
        .padding(.horizontal, 16)
        .padding(.bottom, 8)
    }

    /// Its own view, so the 10 Hz playback clock only redraws the bar, not
    /// the notes and the field under it.
    private func segments(_ model: PlayerModel) -> some View {
        PlayerSegments(model: model)
            .padding(.top, 4)
    }

    private func header(_ model: PlayerModel) -> some View {
        HStack(spacing: 9) {
            if let waffle = model.current {
                Avatar(person: waffle.author, size: 30)
            }
            VStack(alignment: .leading, spacing: 1) {
                Text(name(of: model.current))
                    .font(.subheadline.weight(.semibold))
                Text(detail(model))
                    .font(.system(size: 11.5, weight: .medium))
                    .opacity(0.75)
            }
            .foregroundStyle(.white)
            .lineLimit(1)

            Spacer(minLength: 8)

            VideoCloseButton(action: close)
        }
    }

    // MARK: - Notes

    private func notesColumn(_ model: PlayerModel) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            if !model.notes.isEmpty {
                ScrollView(.vertical, showsIndicators: false) {
                    VStack(alignment: .leading, spacing: 6) {
                        ForEach(model.notes) { note in
                            notePill(note)
                        }
                    }
                }
                .frame(maxHeight: 190)
                .defaultScrollAnchor(.bottom)
            }
            field(model)
        }
    }

    private func notePill(_ note: PlayerModel.Note) -> some View {
        (
            Text(Formats.duration(note.seconds))
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(.white.opacity(0.65))
            + Text("  " + note.text)
                .font(.system(size: 13.5))
        )
        .foregroundStyle(.white)
        .padding(.horizontal, 11)
        .padding(.vertical, 7)
        .background(.black.opacity(0.34), in: .rect(cornerRadius: 15))
    }

    private func field(_ model: PlayerModel) -> some View {
        @Bindable var model = model
        return HStack(spacing: 8) {
            TextField("Add a note", text: $model.draft)
                .focused($typing)
                .submitLabel(.send)
                .onSubmit {
                    model.submitNote()
                    // Stay in the field: a line is a line, not the whole note.
                    typing = true
                }
                .font(.system(size: 14))
                .foregroundStyle(.white)
                .tint(Theme.honey)

            Button {
                copyNotes(model)
            } label: {
                Group {
                    if copied {
                        Text("Copied")
                            .font(.system(size: 11.5, weight: .semibold))
                            .padding(.horizontal, 9)
                            .padding(.vertical, 7)
                    } else {
                        Image(systemName: "doc.on.doc")
                            .font(.system(size: 13, weight: .semibold))
                            .frame(width: 28, height: 28)
                    }
                }
                .foregroundStyle(.white)
                .background(.white.opacity(0.18), in: .capsule)
            }
            .buttonStyle(PressableButtonStyle())
            .disabled(model.notes.isEmpty)
            .opacity(model.notes.isEmpty ? 0.5 : 1)
            .accessibilityLabel("Copy notes")
        }
        .padding(.leading, 14)
        .padding(.trailing, 6)
        .padding(.vertical, 6)
        .background(.white.opacity(0.16), in: .rect(cornerRadius: 22))
        .overlay {
            RoundedRectangle(cornerRadius: 22)
                .strokeBorder(.white.opacity(0.22))
        }
        .onChange(of: typing) { _, focused in
            if focused {
                model.beginTyping(pauses: preferences.pauseWhileTyping)
            } else {
                model.endTyping(resumes: preferences.pauseWhileTyping)
            }
        }
    }

    // MARK: - Actions

    private func close() {
        guard let model else {
            dismiss()
            return
        }
        // A line typed but not sent is a note, so it reaches the After sheet.
        model.submitNote()
        typing = false
        guard !model.notes.isEmpty else {
            dismiss()
            return
        }
        model.pause()
        afterChoice = .close
        showAfter = true
    }

    /// After the last waffle, or on closing with notes: the sheet when it has
    /// something to offer, otherwise straight out.
    private func endSitting(_ model: PlayerModel) {
        // MarkSeen is still committing off-main. The sitting just finished
        // must not count as its own Next and briefly open an empty sheet.
        let conversationID = model.waffles.first?.conversationID
        let hasNext = store.today?.newWaffles.contains { $0.conversationID != conversationID } ?? false
        let myTurn = store.today?.yourTurn.contains { $0.id == model.waffles.first?.conversationID } ?? false
        guard !model.notes.isEmpty || hasNext || myTurn else {
            dismiss()
            return
        }
        model.pause()
        afterChoice = .close
        showAfter = true
    }

    private func afterDismissed() {
        let choice = afterChoice
        afterChoice = .close
        switch choice {
        case .close:
            dismiss()
        case .record(let conversation):
            recording = conversation
        case .next(let waffles):
            model?.reset(to: waffles)
        }
    }

    private func copyNotes(_ model: PlayerModel) {
        UIPasteboard.general.string = model.copyText()
        copied = true
        Task {
            try? await Task.sleep(for: .seconds(1.5))
            copied = false
        }
    }

    private func name(of waffle: Waffle?) -> String {
        guard let waffle else { return "Waffle" }
        return waffle.author.id == store.me.id ? "You" : waffle.author.name
    }

    private func detail(_ model: PlayerModel) -> String {
        guard let waffle = model.current else { return "" }
        var parts: [String] = []
        if let time = store.recordedTimeText(for: waffle) {
            parts.append(time)
        }
        parts.append(Formats.duration(model.duration))
        return parts.joined(separator: " · ")
    }
}

/// The waffle's still over the player until its first frame has played, so
/// opening or moving on never shows a black screen. Only for portrait clips:
/// the still is aspect-filled, and a landscape clip is letterboxed.
private struct PlayerPoster: View {
    let model: PlayerModel

    var body: some View {
        GeometryReader { proxy in
            // Only a still already in memory (the tile that was tapped had
            // it): a placeholder would flash lighter than the black it hides.
            if let waffle = model.current, !model.hasFirstFrame, model.isPortrait,
               let still = ThumbnailCache.shared.cached(waffle.fileURL) {
                Image(uiImage: still)
                    .resizable()
                    .scaledToFill()
                    .frame(width: proxy.size.width, height: proxy.size.height)
                    .clipped()
                    .id(waffle.id)
                    .transition(.opacity)
            }
        }
        .ignoresSafeArea()
        .allowsHitTesting(false)
        .animation(.easeOut(duration: 0.15), value: model.hasFirstFrame)
    }
}

/// One bar per waffle in the sitting, filled as it plays.
private struct PlayerSegments: View {
    let model: PlayerModel

    var body: some View {
        HStack(spacing: 3) {
            ForEach(model.waffles.indices, id: \.self) { segment in
                Capsule()
                    .fill(.white.opacity(0.35))
                    .overlay {
                        GeometryReader { proxy in
                            Capsule()
                                .fill(.white)
                                .frame(width: proxy.size.width * model.progress(at: segment))
                        }
                    }
                    .frame(height: 3)
            }
        }
        .animation(.linear(duration: 0.1), value: model.currentTime)
    }
}

/// An `AVPlayer` in a layer, nothing else: no controls, no chrome.
struct PlayerSurface: UIViewRepresentable {
    let player: AVPlayer
    /// Portrait clips fill the frame; anything else is letterboxed.
    var fills = true

    func makeUIView(context: Context) -> PlayerSurfaceView {
        let view = PlayerSurfaceView()
        view.backgroundColor = .black
        view.playerLayer.videoGravity = gravity
        view.playerLayer.player = player
        return view
    }

    func updateUIView(_ view: PlayerSurfaceView, context: Context) {
        view.playerLayer.player = player
        view.playerLayer.videoGravity = gravity
    }

    private var gravity: AVLayerVideoGravity {
        fills ? .resizeAspectFill : .resizeAspect
    }
}

final class PlayerSurfaceView: UIView {
    override class var layerClass: AnyClass { AVPlayerLayer.self }

    var playerLayer: AVPlayerLayer {
        // `layerClass` above guarantees it.
        layer as! AVPlayerLayer
    }
}
