import Foundation
import WaffleCore

/// Dedicated queue for blocking Go `MediaSource` reads (which may fetch remote
/// blobs over the network on demand) so Swift's cooperative pool is never pinned.
private let mediaSourceQueue = DispatchQueue(
    label: "app.waffle.media-source",
    qos: .userInitiated,
    attributes: .concurrent
)

private struct MediaBox<T>: @unchecked Sendable {
    let value: T
}

/// Sendable handle for a Go `MobileMediaSource` (immutable timeline + thread-safe
/// blob decryption in `core/mobile/media_source.go`).
struct MediaSourceHandle: @unchecked Sendable {
    let raw: MobileMediaSource
}

/// Bounded in-memory LRU cache for decrypted media segments. Keeps plaintext
/// off disk while bounding RAM usage even for long (1000-segment) videos.
struct BoundedSegmentCache: Sendable {
    let maxEntries: Int
    let maxBytes: Int

    private var entries: [String: Data] = [:]
    private var order: [String] = []
    private(set) var totalBytes: Int = 0

    init(maxEntries: Int = 4, maxBytes: Int = 24 * 1024 * 1024) {
        self.maxEntries = max(1, maxEntries)
        self.maxBytes = max(1, maxBytes)
    }

    var count: Int { entries.count }

    mutating func get(_ key: String) -> Data? {
        guard let value = entries[key] else { return nil }
        touch(key)
        return value
    }

    mutating func set(_ key: String, data: Data) {
        if let existing = entries.removeValue(forKey: key) {
            totalBytes -= existing.count
            if let idx = order.firstIndex(of: key) {
                order.remove(at: idx)
            }
        }
        // Strictly enforce byte budget: never cache an entry larger than maxBytes.
        guard data.count <= maxBytes else { return }
        entries[key] = data
        totalBytes += data.count
        order.append(key)
        evictIfNeeded(keeping: key)
    }

    private mutating func touch(_ key: String) {
        if let idx = order.firstIndex(of: key) {
            order.remove(at: idx)
        }
        order.append(key)
    }

    private mutating func evictIfNeeded(keeping protectedKey: String) {
        while entries.count > maxEntries || totalBytes > maxBytes {
            guard let evictIdx = order.firstIndex(where: { $0 != protectedKey }) else { break }
            let victim = order.remove(at: evictIdx)
            if let removed = entries.removeValue(forKey: victim) {
                totalBytes -= removed.count
            }
        }
    }
}

/// An encrypted media source opened through the Go core, either from a local
/// fixture directory (`OpenEncryptedMedia`) or from the network
/// (`OpenRemoteMedia`).
///
/// The decrypted bytes live only in memory (`initCache` + bounded LRU
/// `segmentCache`): the player is fed over `EncryptedMediaServer` and nothing
/// is written back to disk.
actor EncryptedMediaSession {
    static let playlistName = "playlist.m3u8"
    static let initName = "init.mp4"

    enum Failure: LocalizedError {
        case missingFixture
        case core(String)

        var errorDescription: String? {
            switch self {
            case .missingFixture:
                return "The encrypted demo fixture is not in the app bundle."
            case .core(let message):
                return message
            }
        }
    }

    private let folder: URL?
    private let onError: (@Sendable (Error) -> Void)?
    private var source: MobileMediaSource?
    private var durations: [Int64] = []
    private var initCache: Data?
    private var segmentCache: BoundedSegmentCache

    /// Local-directory demo spike initializer.
    init(folder: URL, maxCachedSegments: Int = 4, maxCachedBytes: Int = 24 * 1024 * 1024) {
        self.folder = folder
        self.onError = nil
        self.segmentCache = BoundedSegmentCache(maxEntries: maxCachedSegments, maxBytes: maxCachedBytes)
    }

    /// Network-backed remote encrypted media initializer (from `OpenRemoteMedia`).
    init(
        source: MediaSourceHandle,
        maxCachedSegments: Int = 4,
        maxCachedBytes: Int = 24 * 1024 * 1024,
        onError: (@Sendable (Error) -> Void)? = nil
    ) {
        self.folder = nil
        self.onError = onError
        self.source = source.raw
        self.durations = (0..<source.raw.segmentCount()).map { source.raw.segmentDurationMs($0) }
        self.segmentCache = BoundedSegmentCache(maxEntries: maxCachedSegments, maxBytes: maxCachedBytes)
    }

    /// `fixtures/media/demo-encrypted`, copied into the bundle by
    /// `ios/project.yml` as the folder `demo-encrypted`.
    static func bundledDemoFolder() throws -> URL {
        guard let folder = Bundle.main.url(forResource: "demo-encrypted", withExtension: nil) else {
            throw Failure.missingFixture
        }
        return folder
    }

    /// Opens the record and its blob directory (for local-folder sessions).
    /// Already-opened remote sessions return immediately.
    func open() throws {
        if source != nil { return }
        guard let folder else {
            throw Failure.core("No media folder or remote source provided.")
        }
        let record = try Data(contentsOf: folder.appending(path: "record.json"))
        let blobDir = folder.appending(path: "blobs")
        var error: NSError?
        guard let source = MobileOpenEncryptedMedia(
            record,
            blobDir.path(percentEncoded: false),
            MobileDemoMediaKey(),
            &error
        ) else {
            throw error ?? Failure.core("The core returned no media source.")
        }
        self.source = source
        durations = (0..<source.segmentCount()).map { source.segmentDurationMs($0) }
    }

    var durationMs: Int64 {
        durations.reduce(0, +)
    }

    func playlist() -> String {
        let longest = Double(durations.max() ?? 0) / 1000
        var lines = [
            "#EXTM3U",
            "#EXT-X-VERSION:7",
            "#EXT-X-TARGETDURATION:\(max(1, Int(longest.rounded(.up))))",
            "#EXT-X-MEDIA-SEQUENCE:0",
            "#EXT-X-PLAYLIST-TYPE:VOD",
            "#EXT-X-MAP:URI=\"\(Self.initName)\"",
        ]
        for (index, milliseconds) in durations.enumerated() {
            lines.append(String(format: "#EXTINF:%.3f,", Double(milliseconds) / 1000))
            lines.append("seg\(index).m4s")
        }
        lines.append("#EXT-X-ENDLIST")
        return lines.joined(separator: "\n") + "\n"
    }

    /// The plain fMP4 bytes a playlist name stands for, fetched and decrypted by
    /// the core on demand and kept in a bounded LRU memory cache. nil means the
    /// name is not part of this playlist.
    func bytes(named name: String) async throws -> Data? {
        if name == Self.initName, let initCache {
            return initCache
        }
        if let cached = segmentCache.get(name) {
            return cached
        }
        guard let source else {
            throw Failure.core("The media source is not open.")
        }
        let segmentIndex = Self.segmentIndex(named: name, count: durations.count)
        let boxedSource = MediaBox(value: source)
        let plain: Data?
        do {
            plain = try await withCheckedThrowingContinuation { continuation in
                mediaSourceQueue.async {
                    do {
                        if name == Self.initName {
                            let data = try boxedSource.value.codecInit()
                            continuation.resume(returning: data)
                        } else if let index = segmentIndex {
                            let data = try boxedSource.value.segment(index)
                            continuation.resume(returning: data)
                        } else {
                            continuation.resume(returning: nil)
                        }
                    } catch {
                        continuation.resume(throwing: error)
                    }
                }
            }
        } catch {
            onError?(error)
            throw error
        }
        if let plain {
            if name == Self.initName {
                initCache = plain
            } else {
                segmentCache.set(name, data: plain)
            }
        }
        return plain
    }

    /// Strictly parses `seg<index>.m4s` where `<index>` is canonical non-negative
    /// ASCII digits in `0..<count`.
    static func segmentIndex(named name: String, count: Int) -> Int? {
        guard name.hasPrefix("seg"), name.hasSuffix(".m4s") else { return nil }
        let digits = name.dropFirst("seg".count).dropLast(".m4s".count)
        guard !digits.isEmpty,
              digits.allSatisfy({ $0 >= "0" && $0 <= "9" }),
              digits.count == 1 || digits.first != "0",
              let index = Int(digits),
              index >= 0, index < count else {
            return nil
        }
        return index
    }
}
