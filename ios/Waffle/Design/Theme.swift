import Synchronization
import SwiftUI
import UIKit

/// The sketch palette (`design/ui-build.md`): paper, ink, sub, line, honey, rec.
/// Each token is a dynamic colour, so every screen follows the system
/// appearance without asking which one it is.
enum Theme {
    /// Today pilot, from the studio’s day and dusk roles. Keep player chrome independent.
    enum Today {
        static let paper = dynamic(light: 0xFAF6E9, dark: 0x1D2924)
        static let ink = dynamic(light: 0x243529, dark: 0xFAF6E9)
        static let sub = dynamic(light: 0x646A58, dark: 0xBDC7B5)
        static let moss = dynamic(light: 0x48683D, dark: 0xB3CD98)
        static let onMoss = dynamic(light: 0xFFFAEB, dark: 0x1D2924)
        static let rule = dynamic(light: 0xBFC1A9, dark: 0x4E6256)
        static let honey = Color(hex: 0xEDB956)
        static let onHoney = Color(hex: 0x243529)
    }

    /// Screen background.
    static let paper = dynamic(light: 0xF7F5F2, dark: 0x151413)
    /// Text, and the fill of primary buttons.
    static let ink = dynamic(light: 0x1D1C1A, dark: 0xF3F0EB)
    /// Secondary text.
    static let sub = dynamic(light: 0x8C877F, dark: 0x9A948B)
    /// Separators.
    static let line = dynamic(light: 0xE8E4DD, dark: 0x2A2826)
    /// A card sitting on paper.
    static let card = dynamic(light: 0xFFFFFF, dark: 0x201F1D)
    /// "New" ring, tint, toggles. Fixed in both appearances.
    static let honey = Color(hex: 0xE39B2D)
    /// The paler honey of the logo's waffle grid.
    static let honeySoft = Color(hex: 0xF0CF97)
    /// Record only.
    static let rec = Color(hex: 0xE5483B)

    private static func dynamic(light: UInt32, dark: UInt32) -> Color {
        Color(uiColor: UIColor { traits in
            traits.userInterfaceStyle == .dark ? UIColor(hex: dark) : UIColor(hex: light)
        })
    }
}

extension Color {
    init(hex: UInt32) {
        self.init(uiColor: UIColor(hex: hex))
    }
}

extension UIColor {
    convenience init(hex: UInt32) {
        self.init(
            red: CGFloat((hex >> 16) & 0xFF) / 255,
            green: CGFloat((hex >> 8) & 0xFF) / 255,
            blue: CGFloat(hex & 0xFF) / 255,
            alpha: 1
        )
    }
}

/// Display formatting the sample screens share.
enum Formats {
    /// "0:48" — a clip length, as the sketch shows it.
    static func duration(_ seconds: TimeInterval) -> String {
        let total = max(0, Int(seconds.rounded()))
        return String(format: "%d:%02d", total / 60, total % 60)
    }

    /// "9:41 am" in `zone`. The sketches lowercase the meridiem.
    static func time(_ date: Date, in zone: TimeZone) -> String {
        timeFormatters.withLock { formatters in
            let formatter: DateFormatter
            if let cached = formatters[zone.identifier] {
                formatter = cached
            } else {
                formatter = DateFormatter()
                formatter.locale = Locale(identifier: "en_US_POSIX")
                formatter.timeZone = zone
                formatter.dateFormat = "h:mm a"
                formatters[zone.identifier] = formatter
            }
            return formatter.string(from: date).lowercased()
        }
    }

    /// One formatter per zone: building a `DateFormatter` costs far more than
    /// using one, and rows ask for a time on every render.
    private static let timeFormatters = Mutex<[String: DateFormatter]>([:])
}
