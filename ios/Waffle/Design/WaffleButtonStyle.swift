import SwiftUI

/// The one custom button in the app: depth rather than glass. A subtle vertical
/// gradient, a 1 pt highlight on the top edge, a soft shadow of the button's own
/// colour, and a spring press with a light haptic (`design/ui-build.md`,
/// "Polish (round 1c)").
///
/// Colours come from the palette, so a group of these reads on a dark screen
/// too: set `.environment(\.colorScheme, .dark)` on it to flip ink and paper.
struct WaffleButtonStyle: ButtonStyle {
    enum Kind {
        /// Ink fill: the main action on paper.
        case primary, today
        /// Record red, the one place it is used.
        case record
        /// Paper fill with a hairline: the second choice next to a primary.
        case secondary
        /// A card rather than a capsule, for whole-surface rows.
        case card
    }

    var kind: Kind = .primary
    /// The corner radius of `.card`; the capsule kinds ignore it.
    var cornerRadius: CGFloat = 16

    func makeBody(configuration: Configuration) -> some View {
        WaffleButtonBody(kind: kind, cornerRadius: cornerRadius, configuration: configuration)
    }
}

private struct WaffleButtonBody: View {
    let kind: WaffleButtonStyle.Kind
    let cornerRadius: CGFloat
    let configuration: ButtonStyleConfiguration

    @Environment(\.isEnabled) private var isEnabled

    var body: some View {
        configuration.label
            .foregroundStyle(foreground)
            .background {
                ZStack {
                    // The shadow is cast by the plain shape only: on the whole
                    // button it would be computed from the composited label,
                    // gradient and strokes on every frame of a press or scroll.
                    shape.fill(fill)
                        .shadow(color: shadow, radius: 8, y: 2.5)
                    // About 8% lighter at the top, a shade darker at the bottom.
                    shape.fill(
                        LinearGradient(
                            stops: [
                                .init(color: .white.opacity(0.14), location: 0),
                                .init(color: .white.opacity(0.03), location: 0.55),
                                .init(color: .black.opacity(0.06), location: 1),
                            ],
                            startPoint: .top,
                            endPoint: .bottom
                        )
                    )
                }
            }
            .overlay {
                // The inner highlight, on the top edge only.
                shape.stroke(
                    LinearGradient(
                        colors: [.white.opacity(highlight), .clear],
                        startPoint: .top,
                        endPoint: .center
                    ),
                    lineWidth: 1
                )
            }
            .overlay {
                if kind == .secondary || kind == .card {
                    shape.stroke(border, lineWidth: 1)
                }
            }
            .opacity(isEnabled ? 1 : 0.45)
            .scaleEffect(configuration.isPressed ? 0.97 : 1)
            .animation(.spring(response: 0.3, dampingFraction: 0.62), value: configuration.isPressed)
            .sensoryFeedback(.impact(weight: .light), trigger: configuration.isPressed) { _, pressed in
                pressed
            }
    }

    private var shape: AnyShape {
        switch kind {
        case .card:
            AnyShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
        case .primary, .today, .record, .secondary:
            AnyShape(Capsule(style: .continuous))
        }
    }

    private var fill: Color {
        switch kind {
        case .today: Theme.Today.moss
        case .primary: Theme.ink
        case .record: Theme.rec
        case .secondary: Theme.paper
        case .card: Theme.card
        }
    }

    private var foreground: Color {
        switch kind {
        case .today: Theme.Today.onMoss
        case .primary: Theme.paper
        case .record: .white
        case .secondary, .card: Theme.ink
        }
    }

    private var border: Color {
        kind == .card ? Theme.line : Theme.sub.opacity(0.28)
    }

    private var shadow: Color {
        guard isEnabled else { return .clear }
        switch kind {
        case .primary, .today: return fill.opacity(0.18)
        case .record: return Theme.rec.opacity(0.22)
        case .secondary, .card: return .black.opacity(0.06)
        }
    }

    private var highlight: Double {
        switch kind {
        case .primary, .today, .record: return 0.4
        case .secondary, .card: return 0.5
        }
    }
}

/// The press of `WaffleButtonStyle` without its fill, for icon buttons on video
/// (close, copy, shutter, flip) that draw their own shape.
struct PressableButtonStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .scaleEffect(configuration.isPressed ? 0.92 : 1)
            .animation(.spring(response: 0.3, dampingFraction: 0.62), value: configuration.isPressed)
            .sensoryFeedback(.impact(weight: .light), trigger: configuration.isPressed) { _, pressed in
                pressed
            }
    }
}
