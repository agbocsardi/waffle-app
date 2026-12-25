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
    /// Non-nil when staging or queueing the clip failed; buttons stay enabled for retry.
    var sendError: String?
    var onRetake: () -> Void
    var onSend: () -> Void
    var onClose: () -> Void

    /// Made once, in `task`: a `@State` default would build a new player on
    /// every redraw of the screen that shows this one, only to throw it away.
    @State private var player: AVQueuePlayer?
    @State private var looper: AVPlayerLooper?
    /// Only for a send that takes a while: a local save is usually done before
    /// a spinner could be seen, and flashing one makes it feel slower.
    @State private var showsSpinner = false

    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()

            if let player {
                PlayerSurface(player: player, fills: true)
                    .ignoresSafeArea()
            }

            VideoShade()

            VStack(spacing: 0) {
                ZStack {
                    RecipientChip(text: chipText)
                    HStack {
                        VideoCloseButton(action: onClose)
                            .disabled(isSending)
                        Spacer()
                    }
                }
                .padding(.horizontal, 16)
                .padding(.top, 8)

                Spacer(minLength: 0)

                if let sendError {
                    Text(sendError)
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
                            if showsSpinner {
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
            let player = self.player ?? AVQueuePlayer()
            // A local take: nothing to buffer against.
            player.automaticallyWaitsToMinimizeStalling = false
            player.removeAllItems()
            looper = AVPlayerLooper(player: player, templateItem: AVPlayerItem(url: url))
            self.player = player
            player.play()
        }
        .onDisappear {
            player?.pause()
        }
        .task(id: isSending) {
            showsSpinner = false
            guard isSending else { return }
            try? await Task.sleep(for: .milliseconds(400))
            if !Task.isCancelled { showsSpinner = true }
        }
    }
}
