import Foundation
import WaffleCore

/// The bundled encrypted demo opened through the core's local media source
/// (`OpenEncryptedMedia`, `spec/core-api.md` § Media spike).
///
/// A core call blocks while it reads and hashes one blob, so it runs here, off
/// the main actor. The decrypted bytes live only in `cache`: the player is fed
/// from memory and nothing is written back to disk.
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

    private let folder: URL
    private var source: MobileMediaSource?
    private var durations: [Int64] = []
    private var cache: [String: Data] = [:]

    init(folder: URL) {
        self.folder = folder
    }

    /// `fixtures/media/demo-encrypted`, copied into the bundle by
    /// `ios/project.yml` as the folder `demo-encrypted`.
    static func bundledDemoFolder() throws -> URL {
        guard let folder = Bundle.main.url(forResource: "demo-encrypted", withExtension: nil) else {
            throw Failure.missingFixture
        }
        return folder
    }

    /// Opens the record and its blob directory. Must finish before the playlist
    /// is served, because it is what learns the segment durations.
    func open() throws {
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

    /// The plain fMP4 bytes a playlist name stands for, decrypted by the core
    /// on first use and kept in memory afterwards. nil means the name is not
    /// part of this playlist.
    func bytes(named name: String) throws -> Data? {
        if let cached = cache[name] {
            return cached
        }
        guard let source else {
            throw Failure.core("The media source is not open.")
        }
        let plain: Data
        if name == Self.initName {
            plain = try source.codecInit()
        } else if let index = Self.segmentIndex(named: name) {
            plain = try source.segment(index)
        } else {
            return nil
        }
        cache[name] = plain
        return plain
    }

    /// `seg7.m4s` → 7. Anything else is nil.
    private static func segmentIndex(named name: String) -> Int? {
        guard name.hasPrefix("seg"), name.hasSuffix(".m4s") else { return nil }
        return Int(name.dropFirst("seg".count).dropLast(".m4s".count))
    }
}
