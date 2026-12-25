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

/// An encrypted media source opened through the Go core, either from a local
/// fixture directory (`OpenEncryptedMedia`) or from the network
/// (`OpenRemoteMedia`).
///
/// The decrypted bytes live only in `cache`: the player is fed from memory over
/// `EncryptedMediaServer` and nothing is written back to disk.
actor EncryptedMediaSession {
    /// The playlist names the local playlist uses (`spec/media.md` § The local
    /// playlist). They are the app's own names, never a blob's CID.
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
    private var source: MobileMediaSource?
    private var durations: [Int64] = []
    private var cache: [String: Data] = [:]

    /// Local-directory demo spike initializer.
    init(folder: URL) {
        self.folder = folder
    }

    /// Network-backed remote encrypted media initializer (from `OpenRemoteMedia`).
    init(source: MediaSourceHandle) {
        self.folder = nil
        self.source = source.raw
        self.durations = (0..<source.raw.segmentCount()).map { source.raw.segmentDurationMs($0) }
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

    /// The whole clip's length, the sum of the record's segment durations.
    var durationMs: Int64 {
        durations.reduce(0, +)
    }

    /// The VOD playlist over the record's segments (`spec/media.md` § The local
    /// playlist): `EXT-X-MAP` for the init, one `EXTINF` per segment, and
    /// `EXT-X-ENDLIST` at once so the player never waits for more.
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
    /// the core on first use and kept in memory afterwards. nil means the name
    /// is not part of this playlist.
    func bytes(named name: String) async throws -> Data? {
        if let cached = cache[name] {
            return cached
        }
        guard let source else {
            throw Failure.core("The media source is not open.")
        }
        let boxedSource = MediaBox(value: source)
        let plain: Data? = try await withCheckedThrowingContinuation { continuation in
            mediaSourceQueue.async {
                do {
                    if name == Self.initName {
                        let data = try boxedSource.value.codecInit()
                        continuation.resume(returning: data)
                    } else if let index = Self.segmentIndex(named: name) {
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
        if let plain {
            cache[name] = plain
        }
        return plain
    }

    /// `seg7.m4s` → 7. Anything else is nil.
    private static func segmentIndex(named name: String) -> Int? {
        guard name.hasPrefix("seg"), name.hasSuffix(".m4s") else { return nil }
        return Int(name.dropFirst("seg".count).dropLast(".m4s".count))
    }
}
