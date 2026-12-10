import AVFoundation
import SwiftUI

/// A frame from a clip, filled into the frame the caller gives it. The clips
/// are portrait, so the frame is aspect-filled and never stretched
/// (`design/ui-build.md`, "Look").
struct VideoThumbnail: View {
    let url: URL
    @State private var image: UIImage?

    var body: some View {
        // The frame comes from the caller. `Color.clear` takes exactly the
        // proposed size, so the aspect-filled frame can only overflow inside the
        // overlay, where `clipped()` keeps it.
        Color.clear
            .overlay {
                if let image {
                    Image(uiImage: image)
                        .resizable()
                        .scaledToFill()
                } else {
                    Rectangle().fill(Theme.line)
                }
            }
            .clipped()
            .task(id: url) {
                image = await ThumbnailCache.shared.frame(at: url)
            }
            .accessibilityHidden(true)
    }
}

/// Frames grabbed from the demo clips, kept in memory for the life of the app.
actor ThumbnailCache {
    static let shared = ThumbnailCache()

    private var frames: [URL: UIImage] = [:]
    private var pending: [URL: Task<UIImage?, Never>] = [:]

    func frame(at url: URL) async -> UIImage? {
        if let frame = frames[url] {
            return frame
        }
        if let running = pending[url] {
            return await running.value
        }
        let task = Task { await Self.grab(url) }
        pending[url] = task
        let frame = await task.value
        pending[url] = nil
        frames[url] = frame
        return frame
    }

    /// A frame half a second in, which is past the fade-in of these clips.
    private static func grab(_ url: URL) async -> UIImage? {
        let generator = AVAssetImageGenerator(asset: AVURLAsset(url: url))
        generator.appliesPreferredTrackTransform = true
        generator.maximumSize = CGSize(width: 720, height: 1280)
        generator.requestedTimeToleranceBefore = CMTime(seconds: 0.3, preferredTimescale: 600)
        generator.requestedTimeToleranceAfter = CMTime(seconds: 0.3, preferredTimescale: 600)
        let time = CMTime(seconds: 0.5, preferredTimescale: 600)
        guard let frame = try? await generator.image(at: time) else {
            return nil
        }
        return UIImage(cgImage: frame.image)
    }
}
