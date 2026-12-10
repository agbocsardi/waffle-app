import AVFoundation
import SwiftUI

/// The clip just recorded, looping, with the two decisions left: keep it or
/// retake it, and send it (`design/ui-build.md`, screen 12). The X throws the
/// take away, like leaving Record.
struct ReviewView: View {
    let url: URL
    /// The same chip as Record: who the waffle is for.
    let chipText: String
    var isSending: Bool
    /// The core would not take the clip; the buttons stay, so trying again is one tap.
    var sendFailed = false
    var onRetake: () -> Void
    var onSend: () -> Void
    var onClose: () -> Void

    @State private var player = AVQueuePlayer()
    @State private var looper: AVPlayerLooper?

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            PlayerSurface(player: player, fills: true)
                .ignoresSafeArea()

            VideoShade()

            VStack(spacing: 0) {
                ZStack {
                    RecipientChip(text: chipText)
                    HStack {
                        VideoCloseButton(action: onClose)
                        Spacer()
                    }
                }
                .padding(.horizontal, 16)
                .padding(.top, 8)

                Spacer(minLength: 0)

                if sendFailed {
                    Text("Couldn't save. Try again.")
                        .font(.footnote)
                        .foregroundStyle(.white.opacity(0.85))
                        .multilineTextAlignment(.center)
                        .padding(.horizontal, 20)
                        .padding(.bottom, 8)
                }
                HStack(spacing: 10) {
                    Button(action: onRetake) {
                        Text("Retake")
                            .font(.system(size: 15, weight: .semibold))
                            .frame(maxWidth: .infinity)
                            .frame(height: 46)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .secondary))
                    .disabled(isSending)

                    Button(action: onSend) {
                        Group {
                            if isSending {
                                ProgressView()
                            } else {
                                Text("Send")
                                    .font(.system(size: 15, weight: .semibold))
                            }
                        }
                        .frame(maxWidth: .infinity)
                        .frame(height: 46)
                    }
                    .buttonStyle(WaffleButtonStyle(kind: .primary))
                    .disabled(isSending)
                }
                // Light buttons over dark video.
                .environment(\.colorScheme, .dark)
                .padding(.horizontal, 20)
                .padding(.bottom, 20)
            }
        }
        .task(id: url) {
            MediaAudio.prepareForPlayback()
            player.removeAllItems()
            looper = AVPlayerLooper(player: player, templateItem: AVPlayerItem(url: url))
            player.play()
        }
        .onDisappear {
            player.pause()
        }
    }
}
