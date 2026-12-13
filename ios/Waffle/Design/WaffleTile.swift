import SwiftUI

/// A clip in a portrait frame, with who sent it and how long it is. The "new"
/// ring is honey; nothing else in the app uses a ring.
struct WaffleTile: View {
    let waffle: Waffle
    /// The group's name under the sender's, for group conversations.
    var subtitle: String?
    /// Replaces the sender's name, e.g. "You".
    var label: String?
    var isNew = false
    var ringColor = Theme.honey
    var showsDuration = true
    var cornerRadius: CGFloat = 18

    var body: some View {
        ZStack {
            VideoThumbnail(url: waffle.fileURL)
            LinearGradient(
                colors: [.clear, .black.opacity(0.38)],
                startPoint: .center,
                endPoint: .bottom
            )
        }
        .overlay(alignment: .bottomLeading) {
            VStack(alignment: .leading, spacing: 1) {
                Text(label ?? waffle.author.name)
                    .font(.caption.weight(.semibold))
                    .lineLimit(1)
                if let subtitle {
                    Text(subtitle)
                        .font(.caption2)
                        .opacity(0.85)
                        .lineLimit(2)
                }
            }
            .foregroundStyle(.white)
            .shadow(color: .black.opacity(0.35), radius: 4, y: 1)
            .padding(10)
        }
        .overlay(alignment: .topTrailing) {
            if showsDuration {
                Text(Formats.duration(waffle.duration))
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(.white)
                    .padding(.horizontal, 6)
                    .padding(.vertical, 2)
                    .background(.black.opacity(0.28), in: .capsule)
                    .padding(9)
            }
        }
        .clipShape(.rect(cornerRadius: cornerRadius))
        .padding(isNew ? 3 : 0)
        .overlay {
            if isNew {
                RoundedRectangle(cornerRadius: cornerRadius + 3)
                    .strokeBorder(ringColor, lineWidth: 2)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(
            [label ?? waffle.author.name, subtitle, Formats.duration(waffle.duration)]
                .compactMap { $0 }
                .joined(separator: ", ")
        )
    }
}
