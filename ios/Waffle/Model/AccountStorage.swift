import CryptoKit
import Foundation

/// Account-scoped filesystem layout for local caches (snapshots, blobs, uploads).
/// Each DID gets its own directory so switching accounts never leaks cached data
/// or pending uploads across accounts. Explicit demo mode uses a separate folder.
enum AccountStorage {
    private static let rootDirectoryName = "waffle-cache"

    static func defaultRootDirectory() -> URL {
        URL.applicationSupportDirectory.appending(path: rootDirectoryName, directoryHint: .isDirectory)
    }

    static func accountHash(forDID did: String) -> String {
        let digest = SHA256.hash(data: Data(did.utf8))
        return digest.map { String(format: "%02x", $0) }.joined()
    }

    static func cacheDirectory(forDID did: String, under root: URL = defaultRootDirectory()) -> URL {
        root
            .appending(path: "accounts", directoryHint: .isDirectory)
            .appending(path: accountHash(forDID: did), directoryHint: .isDirectory)
    }

    static func demoCacheDirectory(under root: URL = defaultRootDirectory()) -> URL {
        root.appending(path: "demo", directoryHint: .isDirectory)
    }

    static func ensureDirectory(_ url: URL) throws {
        try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
    }

    static func clearCache(forDID did: String, under root: URL = defaultRootDirectory()) {
        let dir = cacheDirectory(forDID: did, under: root)
        try? FileManager.default.removeItem(at: dir)
    }
}
