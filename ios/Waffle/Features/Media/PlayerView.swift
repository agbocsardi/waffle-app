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

            if let model {
                video(model)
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
            guard ended == true else { return }
            // The sheet is about the notes, not about typing more of them.
            typing = false
            afterChoice = .close
            showAfter = true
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
                    typing = false
                    let third = proxy.size.width / 3
                    if location.x < third {
                        model.previous()
                    } else if location.x > third * 2 {
                        model.next()
                    } else {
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

    private func segments(_ model: PlayerModel) -> some View {
        HStack(spacing: 3) {
            ForEach(model.waffles.indices, id: \.self) { segment in
                GeometryReader { proxy in
                    Capsule()
                        .fill(.white.opacity(0.35))
                        .overlay(alignment: .leading) {
                            Capsule()
                                .fill(.white)
                                .frame(width: proxy.size.width * model.progress(at: segment))
                        }
                }
                .frame(height: 3)
            }
        }
        .animation(.linear(duration: 0.1), value: model.currentTime)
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

            Button(action: close) {
                Image(systemName: "xmark")
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundStyle(.white)
                    .frame(width: 30, height: 30)
                    .background(.black.opacity(0.25), in: .circle)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Close")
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
            .buttonStyle(.plain)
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
        // Closing with notes open shows them first; they go when the player does.
        if model?.notes.isEmpty == false {
            model?.pause()
            afterChoice = .close
            showAfter = true
        } else {
            dismiss()
        }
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
