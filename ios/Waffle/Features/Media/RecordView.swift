import AVFoundation
import SwiftUI
import UIKit

/// Recording a waffle: front camera, one clip for one conversation, then
/// Review (`design/sketches/main-loop.html`, "Record").
struct RecordView: View {
    let conversation: Conversation
    /// Called instead of dismissing when the clip is sent, for callers that have
    /// more than this screen to tear down (the player, and Today's tab).
    var onSent: (() -> Void)?

    @Environment(WaffleStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var model: CameraModel?
    @State private var isSending = false
    @State private var sendError: String?
    @State private var isSent = false

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            if let model {
                if let url = model.recordedURL {
                    ReviewView(
                        url: url,
                        chipText: chipText,
                        isSending: isSending,
                        sendError: sendError,
                        onRetake: retake,
                        onSend: send,
                        onClose: closeRecording
                    )
                } else {
                    camera(model)
                }
            }
        }
        .statusBarHidden()
        .task {
            guard model == nil else { return }
            let model = CameraModel()
            self.model = model
            await model.start()
        }
        .onDisappear {
            if !isSent, !isSending { model?.discard() }
            model?.stop()
        }
    }

    // MARK: - Camera

    private func camera(_ model: CameraModel) -> some View {
        ZStack {
            if model.status == .ready || model.status == .preparing {
                CameraPreview(session: model.session)
                    .ignoresSafeArea()
            }

            VideoShade()

            VStack(spacing: 0) {
                ZStack {
                    chip
                    HStack {
                        closeButton
                        Spacer()
                    }
                }
                .padding(.top, 8)

                Spacer(minLength: 0)

                if let message = message(for: model) {
                    unavailable(message, model: model)
                } else {
                    // A failed take says so above the shutter, not instead of it.
                    if let problem = model.problem {
                        Text(problem)
                            .font(.footnote)
                            .foregroundStyle(.white.opacity(0.85))
                            .multilineTextAlignment(.center)
                            .padding(.bottom, 12)
                    }
                    RecordTimer(model: model)
                        .padding(.bottom, 24)
                    controls(model)
                }
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 20)
        }
    }

    private var chip: some View {
        RecipientChip(text: chipText)
    }

    private func controls(_ model: CameraModel) -> some View {
        ZStack {
            Button {
                if model.isRecording {
                    model.stopRecording()
                } else {
                    Task { await model.startRecording() }
                }
            } label: {
                ZStack {
                    Circle()
                        .stroke(.white, lineWidth: 4)
                        .frame(width: 74, height: 74)
                    RoundedRectangle(cornerRadius: model.isRecording ? 7 : 29)
                        .fill(Theme.rec)
                        .frame(
                            width: model.isRecording ? 30 : 58,
                            height: model.isRecording ? 30 : 58
                        )
                }
            }
            .buttonStyle(PressableButtonStyle())
            .animation(.spring(duration: 0.2), value: model.isRecording)
            .disabled(model.status != .ready || model.isStartingRecording)
            .accessibilityLabel(model.isRecording ? "Stop recording" : "Start recording")

            HStack {
                Spacer()
                Button {
                    Task { await model.flip() }
                } label: {
                    Image(systemName: "arrow.triangle.2.circlepath.camera")
                        .font(.system(size: 18, weight: .medium))
                        .foregroundStyle(.white)
                        .frame(width: 42, height: 42)
                        .background(.black.opacity(0.28), in: .circle)
                }
                .buttonStyle(PressableButtonStyle())
                .disabled(model.status != .ready || model.isRecording || model.isStartingRecording)
                .opacity(model.isRecording || model.isStartingRecording ? 0 : 1)
                .accessibilityLabel("Flip camera")
                .padding(.trailing, 20)
            }
        }
        .frame(height: 74)
    }

    private var closeButton: some View {
        VideoCloseButton {
            dismiss()
        }
    }

    /// The inline answer to a camera that cannot be used: no settings sheet, no
    /// alert, and a way out that works.
    private func unavailable(_ message: String, model: CameraModel) -> some View {
        VStack(spacing: 14) {
            Spacer()
            Text(message)
                .font(.callout)
                .foregroundStyle(.white.opacity(0.85))
                .multilineTextAlignment(.center)
            HStack(spacing: 10) {
                if model.status == .deniedCamera || model.status == .deniedMicrophone {
                    Button {
                        guard let url = URL(string: UIApplication.openSettingsURLString) else { return }
                        UIApplication.shared.open(url)
                    } label: {
                        Text("Open Settings")
                            .font(.system(size: 15, weight: .semibold))
                            .padding(.horizontal, 18)
                            .padding(.vertical, 12)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .secondary))
                } else if model.status == .noCamera {
                    #if DEBUG
                    Button {
                        useDemoClip(model)
                    } label: {
                        Text("Use a demo clip")
                            .font(.system(size: 15, weight: .semibold))
                            .padding(.horizontal, 18)
                            .padding(.vertical, 12)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .primary))
                    #endif
                }
            }
            // Light buttons over the black stand-in.
            .environment(\.colorScheme, .dark)
            Spacer()
        }
        .padding(.horizontal, 32)
    }

    // MARK: - Actions

    private func retake() {
        Task { await model?.retake() }
    }

    /// Review's X: the take goes and so does the recording flow, exactly as if
    /// the close button on the camera had been used.
    private func closeRecording() {
        guard !isSending else { return }
        dismiss()
    }

    private func send() {
        guard let url = model?.recordedURL, !isSending else { return }
        isSending = true
        sendError = nil
        Task {
            let outcome = await store.send(to: conversation.id, fileURL: url)
            isSending = false
            switch outcome {
            case .savedLocally, .queuedForUpload:
                isSent = true
                if let onSent {
                    onSent()
                } else {
                    dismiss()
                }
            case let .failed(message):
                sendError = message
            }
        }
    }

    private func useDemoClip(_ model: CameraModel) {
        guard let url = Recordings.demoMovieURL() else {
            return
        }
        model.useClip(url)
    }

    private var chipText: String {
        var parts = [conversation.title]
        if conversation.kind == .direct,
           let peer = conversation.members.first,
           let time = store.localTimeText(for: peer) {
            parts.append("\(time) there")
        }
        return parts.joined(separator: " · ")
    }

    private func message(for model: CameraModel) -> String? {
        switch model.status {
        case .preparing, .ready:
            return nil
        case .noCamera:
            return "No camera on this device"
        case .deniedCamera:
            return "Waffle needs the camera. Turn it on in Settings."
        case .deniedMicrophone:
            return "Waffle needs the microphone. Turn it on in Settings."
        }
    }
}

/// Elapsed only, "m:ss": 2:00 is a target, not a limit, so the line turns honey
/// there and keeps counting (`spec/media.md`, "Recording"). Its own view, so the
/// once-per-second count redraws only this line, not the camera screen around it.
private struct RecordTimer: View {
    let model: CameraModel

    var body: some View {
        Text(Formats.duration(model.elapsed))
            .font(.system(size: 13, weight: .semibold))
            .foregroundStyle(model.elapsed >= CameraModel.targetDuration ? Theme.honey : .white)
            .monospacedDigit()
    }
}
