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
    @State private var sendFailed = false
    @State private var isSent = false

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            if let model {
                if let url = model.recordedURL {
                    ReviewView(
                        url: url,
                        isSending: isSending,
                        sendFailed: sendFailed,
                        onRetake: retake,
                        onSend: send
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
            if !isSent { model?.discard() }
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
                    timer(model)
                        .padding(.bottom, 24)
                    controls(model)
                }
            }
            .padding(.horizontal, 16)
            .padding(.bottom, 20)
        }
    }

    private var chip: some View {
        Text(chipText)
            .font(.system(size: 13.5, weight: .semibold))
            .foregroundStyle(.white)
            .padding(.horizontal, 13)
            .padding(.vertical, 7)
            .background(.black.opacity(0.3), in: .capsule)
            .lineLimit(1)
    }

    private func timer(_ model: CameraModel) -> some View {
        HStack(spacing: 3) {
            Text(Formats.duration(model.elapsed))
                .font(.system(size: 13, weight: .semibold))
            Text("/ \(Formats.duration(CameraModel.maximumDuration))")
                .font(.system(size: 13))
                .opacity(0.65)
        }
        .foregroundStyle(.white)
        .monospacedDigit()
    }

    private func controls(_ model: CameraModel) -> some View {
        ZStack {
            Button {
                if model.isRecording {
                    model.stopRecording()
                } else {
                    model.startRecording()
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
            .buttonStyle(.plain)
            .animation(.spring(duration: 0.2), value: model.isRecording)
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
                .buttonStyle(.plain)
                .disabled(model.isRecording)
                .opacity(model.isRecording ? 0 : 1)
                .accessibilityLabel("Flip camera")
                .padding(.trailing, 20)
            }
        }
        .frame(height: 74)
    }

    private var closeButton: some View {
        Button {
            dismiss()
        } label: {
            Image(systemName: "xmark")
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(.white)
                .frame(width: 30, height: 30)
                .background(.black.opacity(0.25), in: .circle)
        }
        .buttonStyle(.plain)
        .accessibilityLabel("Close")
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
            if model.status == .deniedCamera || model.status == .deniedMicrophone {
                Button("Open Settings") {
                    guard let url = URL(string: UIApplication.openSettingsURLString) else { return }
                    UIApplication.shared.open(url)
                }
                .buttonStyle(.bordered)
                .buttonBorderShape(.capsule)
                .tint(.white)
            } else if model.status == .noCamera {
                #if DEBUG
                Button("Use a demo clip") {
                    useDemoClip(model)
                }
                .buttonStyle(.borderedProminent)
                .buttonBorderShape(.capsule)
                .tint(Theme.honey)
                #endif
            }
            Spacer()
        }
        .padding(.horizontal, 32)
    }

    // MARK: - Actions

    private func retake() {
        model?.retake()
    }

    private func send() {
        guard let url = model?.recordedURL, !isSending else { return }
        isSending = true
        sendFailed = false
        Task {
            let sent = await store.send(to: conversation.id, fileURL: url)
            isSending = false
            // The clip stays on Review with Send still there to try again.
            guard sent else {
                sendFailed = true
                return
            }
            isSent = true
            if let onSent {
                onSent()
            } else {
                dismiss()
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
