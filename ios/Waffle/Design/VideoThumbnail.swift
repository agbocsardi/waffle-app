import AVFoundation
import CryptoKit
import Synchronization
import SwiftUI

/// A frame from a clip, filled into the frame the caller gives it. The clips
/// are portrait, so the frame is aspect-filled and never stretched
/// (`design/ui-build.md`, "Look").
struct VideoThumbnail: View {
    let url: URL
    /// The frame this view loaded itself, with the clip it belongs to, so a
    /// reused view never shows the last clip's frame.
    @State private var loaded: Loaded?

    private struct Loaded {
        let url: URL
        let image: UIImage
    }

    var body: some View {
        // A frame already in memory is drawn on the first pass, so tiles that
        // come back on screen never flash the placeholder.
        let image = loaded?.url == url ? loaded?.image : ThumbnailCache.shared.cached(url)

        // The frame comes from the caller. `Color.clear` takes exactly the
        // proposed size, so the aspect-filled frame can only overflow inside the
        // overlay, where `clipped()` keeps it.
        Color.clear
            .overlay {
                if let image {
                    Image(uiImage: image)
                        .resizable()
                        .scaledToFill()
                        .transition(.opacity)
                } else {
                    Rectangle().fill(Theme.line)
                }
            }
            .clipped()
            .task(id: url) {
                // Held here too, so the memory cache evicting it later does
                // not blank a tile that is still on screen.
                if let image = ThumbnailCache.shared.cached(url) {
                    loaded = Loaded(url: url, image: image)
                    return
                }
                guard let image = await ThumbnailCache.shared.frame(at: url) else { return }
                withAnimation(.easeOut(duration: 0.15)) {
                    loaded = Loaded(url: url, image: image)
                }
            }
            .accessibilityHidden(true)
    }
}

/// Frames grabbed from clips: in memory while there is room, and on disk in
/// Caches so the next launch draws them without decoding any video.
final class ThumbnailCache: Sendable {
    static let shared = ThumbnailCache()

    /// The largest tile is about half the screen wide; a portrait frame
    /// aspect-filled into it needs about this many pixels at 3x.
    private static let maximumSize = CGSize(width: 540, height: 960)

    private let memory = MemoryCache()
    private let running = Mutex<[URL: Task<UIImage?, Never>]>([:])
    /// One speculative load at a time; rows appearing together must not spawn
    /// a decoder for every clip and compete with playback or the first frame.
    private let pendingPrefetch = Mutex<Set<URL>?>(nil)
    private let decoder = FrameDecoder()
    // First touched by a disk lookup on the worker, never by a view's
    // synchronous memory lookup.
    private static let directory: URL = {
        let directory = URL.cachesDirectory.appending(path: "thumbnails", directoryHint: .isDirectory)
        try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        return directory
    }()

    private init() {}

    /// The frame when it is already in memory. Cheap enough for a view's body.
    func cached(_ url: URL) -> UIImage? {
        memory.image(for: url)
    }

    /// The frame, from memory, disk or the clip, in that order. Concurrent asks
    /// for one clip share one load.
    func frame(at url: URL) async -> UIImage? {
        if let image = memory.image(for: url) {
            return image
        }
        let task = running.withLock { running in
            if let task = running[url] {
                return task
            }
            let task = Task<UIImage?, Never>.detached(priority: .userInitiated) { [self] in
                // Only the producer removes its entry. A late waiter must
                // never remove a retry that started after a failed load.
                defer { self.running.withLock { $0[url] = nil } }
                if let image = memory.image(for: url) { return image }
                return await load(url)
            }
            running[url] = task
            return task
        }
        return await task.value
    }

    /// Warms the cache for clips about to be shown, so their tiles appear
    /// with a frame rather than a placeholder.
    func prefetch(_ urls: some Sequence<URL>) {
        let missing = Set(urls.filter { memory.image(for: $0) == nil })
        guard !missing.isEmpty else { return }
        let shouldStart = pendingPrefetch.withLock { pending in
            if pending != nil {
                pending?.formUnion(missing)
                return false
            }
            pending = missing
            return true
        }
        guard shouldStart else { return }
        Task.detached(priority: .utility) { [self] in
            while let url = nextPrefetch() {
                _ = await frame(at: url)
            }
        }
    }

    private func nextPrefetch() -> URL? {
        pendingPrefetch.withLock { pending in
            guard let url = pending?.popFirst() else {
                pending = nil
                return nil
            }
            return url
        }
    }

    private func load(_ url: URL) async -> UIImage? {
        let file = diskURL(for: url)
        if let file, let image = UIImage(contentsOfFile: file.path(percentEncoded: false)),
           let decoded = await image.byPreparingForDisplay() {
            memory.set(decoded, for: url)
            return decoded
        }
        guard let frame = await decoder.grab(url) else { return nil }
        let image = UIImage(cgImage: frame)
        memory.set(image, for: url)
        if let file, let data = image.jpegData(compressionQuality: 0.8) {
            try? data.write(to: file, options: .atomic)
        }
        return image
    }

    /// The disk entry for a clip: its path, size and modification date, so a
    /// replaced file never reuses an old frame. Nil for something that is not
    /// a readable file.
    private func diskURL(for url: URL) -> URL? {
        guard url.isFileURL,
              let values = try? url.resourceValues(forKeys: [.fileSizeKey, .contentModificationDateKey]),
              let size = values.fileSize, size > 0 else { return nil }
        let stamp = values.contentModificationDate?.timeIntervalSince1970 ?? 0
        let key = "\(url.path(percentEncoded: false))|\(size)|\(stamp)|\(Self.maximumSize)"
        let digest = SHA256.hash(data: Data(key.utf8)).map { String(format: "%02x", $0) }.joined()
        return Self.directory.appending(path: "\(digest).jpg")
    }

    // Disk hits bypass the video decoder. On a cold scroll, allow two
    // extractions in flight, including the single speculative worker.
    private actor FrameDecoder {
        private var available = 2
        private var waiting: [CheckedContinuation<Void, Never>] = []

        func grab(_ url: URL) async -> CGImage? {
            if available > 0 {
                available -= 1
            } else {
                await withCheckedContinuation { waiting.append($0) }
            }
            defer {
                if waiting.isEmpty {
                    available += 1
                } else {
                    waiting.removeFirst().resume()
                }
            }

            let generator = AVAssetImageGenerator(asset: AVURLAsset(url: url))
            generator.appliesPreferredTrackTransform = true
            generator.maximumSize = maximumSize
            generator.requestedTimeToleranceBefore = CMTime(seconds: 0.3, preferredTimescale: 600)
            generator.requestedTimeToleranceAfter = CMTime(seconds: 0.3, preferredTimescale: 600)
            let time = CMTime(seconds: 0.5, preferredTimescale: 600)
            return try? await generator.image(at: time).image
        }
    }
}

/// `NSCache` is thread-safe; this only gives it typed keys and a byte budget.
private final class MemoryCache: @unchecked Sendable {
    private let cache: NSCache<NSURL, UIImage> = {
        let cache = NSCache<NSURL, UIImage>()
        cache.totalCostLimit = 64 * 1024 * 1024
        return cache
    }()

    func image(for url: URL) -> UIImage? {
        cache.object(forKey: url as NSURL)
    }

    func set(_ image: UIImage, for url: URL) {
        let bytes = image.cgImage.map { $0.bytesPerRow * $0.height } ?? 0
        cache.setObject(image, forKey: url as NSURL, cost: bytes)
    }
}
