import SwiftUI

/// The dark gradient over a full-screen video or camera feed: a light top shade
/// and a deeper bottom one, so the header, note pills and field read over a
/// bright frame (`design/sketches/main-loop.html`, `.shade`).
struct VideoShade: View {
    var body: some View {
        GeometryReader { proxy in
            VStack(spacing: 0) {
                LinearGradient(
                    colors: [.black.opacity(0.35), .clear],
                    startPoint: .top,
                    endPoint: .bottom
                )
                .frame(height: proxy.size.height * 0.22)
                Spacer(minLength: 0)
                LinearGradient(
                    colors: [.clear, .black.opacity(0.55)],
                    startPoint: .top,
                    endPoint: .bottom
                )
                .frame(height: proxy.size.height * 0.35)
            }
        }
        .ignoresSafeArea()
        .allowsHitTesting(false)
        .accessibilityHidden(true)
    }
}

/// Who a recording is for, in the same place on Record and Review: "Anna ·
/// 5:43 pm there", or the group's name. Not a control.
struct RecipientChip: View {
    let text: String

    var body: some View {
        Text(text)
            .font(.system(size: 13.5, weight: .semibold))
            .foregroundStyle(.white)
            .lineLimit(1)
            .padding(.horizontal, 13)
            .padding(.vertical, 7)
            .background(.black.opacity(0.3), in: .capsule)
    }
}

/// The X on a full-screen video: watching, recording or reviewing.
struct VideoCloseButton: View {
    var action: () -> Void

    var body: some View {
        Button(action: action) {
            Image(systemName: "xmark")
                .font(.system(size: 13, weight: .semibold))
                .foregroundStyle(.white)
                .frame(width: 30, height: 30)
                .background(.black.opacity(0.25), in: .circle)
                // A 44 pt target around the 30 pt circle.
                .frame(width: 44, height: 44)
                .contentShape(.rect)
        }
        .buttonStyle(PressableButtonStyle())
        .accessibilityLabel("Close")
    }
}
