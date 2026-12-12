import ImageIO
import SwiftUI
import UniformTypeIdentifiers

/// A person's avatar: their photo when the profile has one, otherwise the
/// initial on a per-person colour (`design/ui-build.md`, "Look").
struct Avatar: View {
    let name: String
    let colorHex: UInt32
    var photoData: Data?
    var size: CGFloat = 40

    var body: some View {
        Group {
            if let photoData, let image = AvatarPhoto.image(from: photoData) {
                Image(uiImage: image)
                    .resizable()
                    .scaledToFill()
            } else {
                Text(initial)
                    .font(.system(size: size * 0.36, weight: .semibold))
                    .foregroundStyle(.white)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(Color(hex: colorHex))
            }
        }
        .frame(width: size, height: size)
        .clipShape(.circle)
        // Decorative: the name is always written next to it.
        .accessibilityHidden(true)
    }

    private var initial: String {
        name.first.map { String($0).uppercased() } ?? "?"
    }
}

extension Avatar {
    init(person: Person, photoData: Data? = nil, size: CGFloat = 40) {
        self.init(name: person.name, colorHex: person.colorHex, photoData: photoData, size: size)
    }
}

/// Overlapping avatars for a group: the first two members, like the sketch
/// (`.stack`): the back one top-left, the front one smaller, at the bottom-right
/// and ringed in the background colour, so both initials read.
struct StackedAvatars: View {
    let members: [Person]
    var size: CGFloat = 40

    var body: some View {
        let small = size * 0.62
        ZStack(alignment: .topLeading) {
            if let first = members.first {
                Avatar(person: first, size: small)
            }
            if members.count > 1 {
                Avatar(person: members[1], size: small)
                    .padding(2)
                    .background(Theme.paper, in: .circle)
                    .offset(x: size - small - 2, y: size - small - 2)
            }
        }
        .frame(width: size, height: size, alignment: .topLeading)
        .accessibilityHidden(true)
    }
}

/// The avatar of a conversation: the peer, or a stack for a group.
struct ConversationAvatar: View {
    let conversation: Conversation
    var size: CGFloat = 40

    var body: some View {
        switch conversation.kind {
        case .direct:
            if let peer = conversation.members.first {
                Avatar(person: peer, size: size)
            } else {
                Avatar(name: conversation.title, colorHex: 0xCFC8BD, size: size)
            }
        case .group:
            StackedAvatars(members: conversation.members, size: size)
        }
    }
}

/// Profile photos, decoded once at avatar size instead of at full camera
/// resolution on every render.
enum AvatarPhoto {
    /// Enough for the largest avatar (78 pt) at 3x.
    private static let pixels = 256
    /// What is stored: small enough that `UserDefaults`, which rewrites its
    /// whole file on every change and reads it at launch, stays light.
    private static let storedPixels = 512

    /// `NSCache` is thread-safe.
    nonisolated(unsafe) private static let cache: NSCache<NSData, UIImage> = {
        let cache = NSCache<NSData, UIImage>()
        cache.countLimit = 8
        return cache
    }()

    static func image(from data: Data) -> UIImage? {
        let key = data as NSData
        if let image = cache.object(forKey: key) {
            return image
        }
        guard let image = downsampled(data, to: pixels).map(UIImage.init(cgImage:)) else {
            return nil
        }
        cache.setObject(image, forKey: key)
        return image
    }

    /// A picked photo shrunk to a small JPEG, for storing. Nil when it is not
    /// an image.
    static func storable(_ data: Data) -> Data? {
        guard let image = downsampled(data, to: storedPixels) else { return nil }
        let output = NSMutableData()
        guard let destination = CGImageDestinationCreateWithData(
            output, UTType.jpeg.identifier as CFString, 1, nil
        ) else { return nil }
        CGImageDestinationAddImage(
            destination, image, [kCGImageDestinationLossyCompressionQuality: 0.85] as CFDictionary
        )
        guard CGImageDestinationFinalize(destination) else { return nil }
        return output as Data
    }

    /// ImageIO's thumbnailer reads only what it needs and honours the EXIF
    /// orientation, unlike decoding the whole image and scaling it.
    private static func downsampled(_ data: Data, to pixels: Int) -> CGImage? {
        let sourceOptions = [kCGImageSourceShouldCache: false] as CFDictionary
        guard let source = CGImageSourceCreateWithData(data as CFData, sourceOptions) else { return nil }
        let options = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceThumbnailMaxPixelSize: pixels,
        ] as CFDictionary
        return CGImageSourceCreateThumbnailAtIndex(source, 0, options)
    }
}
