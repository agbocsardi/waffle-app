import AVFoundation
import SwiftUI

/// The clip just recorded, looping, with the two decisions left: keep it or
/// retake it, and send it (`design/ui-build.md`, screen 12).
struct ReviewView: View {
    let url: URL
    var isSending: Bool
    /// The core would not take the clip; the buttons stay, so trying again is one tap.
    var sendFailed = false
    var onRetake: () -> Void
    var onSend: () -> Void

    @State private var player = AVQueuePlayer()
    @State private var looper: AVPlayerLooper?

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            PlayerSurface(player: player, fills: true)
                .ignoresSafeArea()

            VStack(spacing: 10) {
                Spacer(minLength: 0)
                if sendFailed {
                    Text("Couldn't save. Try again.")
                        .font(.footnote)
                        .foregroundStyle(.white.opacity(0.85))
                        .multilineTextAlignment(.center)
                        .padding(.horizontal, 20)
                }
                HStack(spacing: 10) {
                    Button(action: onRetake) {
                        Text("Retake")
                            .font(.system(size: 15, weight: .semibold))
                            .foregroundStyle(.white)
                            .frame(maxWidth: .infinity)
                            .frame(height: 46)
                    }
                    .buttonStyle(.bordered)
                    .buttonBorderShape(.capsule)
                    .tint(.white)
                    .disabled(isSending)

                    Button(action: onSend) {
                        Group {
                            if isSending {
                                ProgressView().tint(.black)
                            } else {
                                Text("Send")
                                    .font(.system(size: 15, weight: .semibold))
                            }
                        }
                        // The tint is white, so the label has to say what it is.
                        .foregroundStyle(.black)
                        .frame(maxWidth: .infinity)
                        .frame(height: 46)
                    }
                    .buttonStyle(.borderedProminent)
                    .buttonBorderShape(.capsule)
                    .tint(.white)
                    .disabled(isSending)
                }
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
