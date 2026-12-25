import Foundation
import WaffleCore

/// Plain Sendable projection of `MobileProfile` from `core/mobile/profile.go`.
struct ProfileSnapshot: Equatable, Sendable {
    var did: String
    var handle: String
    var displayName: String
    var timeZone: String
    var avatarCID: String
    var avatarURL: String
    var updatedAt: Date?
    var fromBluesky: Bool

    init(
        did: String,
        handle: String = "",
        displayName: String = "",
        timeZone: String = "",
        avatarCID: String = "",
        avatarURL: String = "",
        updatedAt: Date? = nil,
        fromBluesky: Bool = false
    ) {
        self.did = did
        self.handle = handle
        self.displayName = displayName
        self.timeZone = timeZone
        self.avatarCID = avatarCID
        self.avatarURL = avatarURL
        self.updatedAt = updatedAt
        self.fromBluesky = fromBluesky
    }

    init(mobile raw: MobileProfile) {
        self.did = raw.did
        self.handle = raw.handle
        self.displayName = raw.displayName
        self.timeZone = raw.timeZone
        self.avatarCID = raw.avatarCID
        self.avatarURL = raw.avatarURL
        self.updatedAt = raw.updatedAtMs > 0
            ? Date(timeIntervalSince1970: TimeInterval(raw.updatedAtMs) / 1000)
            : nil
        self.fromBluesky = raw.fromBluesky
    }
}

private let profileQueue = DispatchQueue(
    label: "app.waffle.profile",
    qos: .userInitiated,
    attributes: .concurrent
)

private struct ProfileBox<T>: @unchecked Sendable {
    let value: T
}

private func runProfileBlocking<T>(_ work: ProfileBox<() throws -> T>) async throws -> T {
    let result: ProfileBox<T> = try await withCheckedThrowingContinuation { continuation in
        profileQueue.async {
            continuation.resume(with: Result { ProfileBox(value: try work.value()) })
        }
    }
    return result.value
}

/// Owns `MobileProfileClient` off the main actor for reading/writing public
/// `app.sippy.temp.profile` records and previewing explicit Bluesky imports.
actor ProfileService {
    static let shared = ProfileService()
    static let maxAvatarDownloadBytes = 2 * 1024 * 1024

    private var client: MobileProfileClient?

    private func profileClient() async throws -> MobileProfileClient {
        if let client {
            return client
        }
        await CoreSetup.ready()
        if let client {
            return client
        }
        var error: NSError?
        guard let created = MobileNewProfileClient(&error) else {
            throw error ?? CoreError.unavailable("the profile client")
        }
        client = created
        return created
    }

    func fetchProfile(did: String) async throws -> ProfileSnapshot {
        let client = try await profileClient()
        return try await runProfileBlocking(ProfileBox {
            let raw = try client.fetchProfile(did)
            return ProfileSnapshot(mobile: raw)
        })
    }

    func previewBlueskyImport(actor: String) async throws -> ProfileSnapshot {
        let client = try await profileClient()
        return try await runProfileBlocking(ProfileBox {
            let raw = try client.previewBlueskyImport(actor)
            return ProfileSnapshot(mobile: raw)
        })
    }

    /// Saves the profile through the account's shared SessionCoordinator so
    /// OAuth refresh and DPoP nonce handling are never duplicated by a
    /// separate ProfileClient refresh authority. Avatar semantics are explicit:
    /// non-empty bytes replace, empty bytes + removeAvatar clears, empty bytes
    /// + !removeAvatar preserves the published remote avatar.
    func saveProfile(
        coordinator: CoordinatorHandle,
        displayName: String,
        timeZone: String,
        avatarBytes: Data?,
        avatarMime: String,
        removeAvatar: Bool
    ) async throws -> ProfileSnapshot {
        let client = try await profileClient()
        let coord = coordinator.raw
        return try await runProfileBlocking(ProfileBox {
            let raw = try client.saveProfile(
                with: coord,
                displayName: displayName,
                timeZone: timeZone,
                avatarBytes: avatarBytes,
                avatarMime: avatarMime,
                removeAvatar: removeAvatar
            )
            return ProfileSnapshot(mobile: raw)
        })
    }

    /// Fetches the user's existing public avatar blob from their PDS, verifies
    /// its raw CID via `MobileCIDForRaw`, and returns both bytes and MIME type.
    func fetchVerifiedAvatarBlob(pdsURL: String, did: String, cid: String) async -> (data: Data, mimeType: String)? {
        guard !cid.isEmpty,
              var components = URLComponents(string: pdsURL),
              components.scheme?.lowercased() == "https" else {
            return nil
        }
        components.path = "/xrpc/com.atproto.sync.getBlob"
        components.queryItems = [
            URLQueryItem(name: "did", value: did),
            URLQueryItem(name: "cid", value: cid),
        ]
        guard let url = components.url,
              let downloaded = await downloadBoundedBytes(from: url, maxBytes: Self.maxAvatarDownloadBytes) else {
            return nil
        }
        var error: NSError?
        let computed = MobileCIDForRaw(downloaded.data, &error)
        guard error == nil, computed == cid else { return nil }
        let mime = Self.resolvedImageMimeType(header: downloaded.mimeType, data: downloaded.data)
        return (downloaded.data, mime)
    }

    /// Downloads a public Bluesky avatar image (HTTPS only, streaming-bounded
    /// at 2 MB) so the user can explicitly import it into their Sippy profile.
    func downloadBlueskyAvatar(from rawURL: String) async -> Data? {
        guard let url = URL(string: rawURL), url.scheme?.lowercased() == "https" else {
            return nil
        }
        guard let downloaded = await downloadBoundedBytes(from: url, maxBytes: Self.maxAvatarDownloadBytes) else {
            return nil
        }
        return await Task.detached(priority: .userInitiated) {
            AvatarPhoto.storable(downloaded.data)
        }.value
    }

    /// Streams an HTTPS response byte-by-byte and aborts immediately if it
    /// exceeds `maxBytes`, preventing unbounded memory growth from untrusted URLs.
    private func downloadBoundedBytes(from url: URL, maxBytes: Int) async -> (data: Data, mimeType: String?)? {
        var request = URLRequest(url: url)
        request.timeoutInterval = 15
        guard let (bytes, response) = try? await URLSession.shared.bytes(for: request),
              let http = response as? HTTPURLResponse,
              (200..<300).contains(http.statusCode) else {
            return nil
        }
        if http.expectedContentLength > Int64(maxBytes) {
            return nil
        }
        var buffer = Data()
        do {
            // `AsyncBytes` yields `UInt8` (1 byte at a time), so `>= maxBytes`
            // strictly prevents exceeding `maxBytes`.
            for try await byte in bytes {
                if buffer.count >= maxBytes {
                    return nil
                }
                buffer.append(byte)
            }
            guard !buffer.isEmpty else { return nil }
            let rawMime = http.value(forHTTPHeaderField: "Content-Type")?
                .split(separator: ";").first?
                .trimmingCharacters(in: .whitespacesAndNewlines)
                .lowercased()
            return (buffer, rawMime)
        } catch {
            return nil
        }
    }

    private static func resolvedImageMimeType(header: String?, data: Data) -> String {
        if let header, header.hasPrefix("image/") {
            return header
        }
        if data.starts(with: [0x89, 0x50, 0x4E, 0x47]) { return "image/png" }
        if data.starts(with: [0xFF, 0xD8, 0xFF]) { return "image/jpeg" }
        if data.count >= 12,
           data.starts(with: [0x52, 0x49, 0x46, 0x46]),
           data[8..<12].elementsEqual([0x57, 0x45, 0x42, 0x50]) {
            return "image/webp"
        }
        return "image/jpeg"
    }
}
