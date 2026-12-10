import SwiftUI

/// Placeholder for the round 1b camera: it can still send the bundled clip as my
/// waffle, so "Your turn" → done → quiet day is testable now.
struct RecordView: View {
    let conversation: Conversation
    /// Called instead of dismissing when the clip is sent.
    var onSent: (() -> Void)?
    @Environment(SampleStore.self) private var store
    @Environment(\.dismiss) private var dismiss
    @State private var isSending = false
    @State private var problem: String?

    var body: some View {
        ZStack(alignment: .topLeading) {
            Color.black.ignoresSafeArea()

            VStack(spacing: 12) {
                Text(conversation.title)
                    .font(.headline)
                    .foregroundStyle(.white)
                Text("Recording arrives in round 1b.")
                    .font(.footnote)
                    .foregroundStyle(.white.opacity(0.6))

                if let problem {
                    Text(problem)
                        .font(.footnote)
                        .foregroundStyle(Theme.rec)
                        .multilineTextAlignment(.center)
                        .padding(.horizontal, 32)
                }

                Button(action: pretendSend) {
                    if isSending {
                        ProgressView().tint(.white)
                    } else {
                        Text("Pretend send")
                    }
                }
                .buttonStyle(.borderedProminent)
                .tint(Theme.rec)
                .disabled(isSending)
                .padding(.top, 8)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)

            Button {
                dismiss()
            } label: {
                Image(systemName: "xmark")
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(.white)
                    .frame(width: 32, height: 32)
                    .background(.white.opacity(0.2), in: .circle)
            }
            .accessibilityLabel("Close")
            .padding(16)
        }
    }

    private func pretendSend() {
        guard let clip = Bundle.main.url(forResource: "mum", withExtension: "mp4", subdirectory: "demo") else {
            problem = "The demo clip is missing from the app bundle."
            return
        }
        isSending = true
        Task {
            await store.addMyWaffle(to: conversation.id, fileURL: clip)
            isSending = false
            if let onSent {
                onSent()
            } else {
                dismiss()
            }
        }
    }
}
