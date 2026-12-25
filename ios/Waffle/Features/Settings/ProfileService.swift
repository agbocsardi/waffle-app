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

    func saveProfile(
        session: StoredSession,
        displayName: String,
        timeZone: String,
        avatarBytes: Data?,
        avatarMime: String
    ) async throws -> ProfileSnapshot {
        let client = try await profileClient()
        guard let signer = try KeychainSigner.load(keyID: session.dpopKeyID) else {
            throw AuthError.keyUnavailable
        }
        let coreSession = session.coreSession()
        return try await runProfileBlocking(ProfileBox {
            let raw = try client.saveProfile(
                coreSession,
                signer: signer,
                displayName: displayName,
                timeZone: timeZone,
                avatarBytes: avatarBytes,
                avatarMime: avatarMime
            )
            return ProfileSnapshot(mobile: raw)
        })
    }

    /// Downloads a public Bluesky avatar image (HTTPS only, capped at 2 MB) so
    /// the user can explicitly import it into their Sippy profile.
    func downloadBlueskyAvatar(from rawURL: String) async -> Data? {
        guard let url = URL(string: rawURL), url.scheme?.lowercased() == "https" else {
            return nil
        }
        var request = URLRequest(url: url)
        request.timeoutInterval = 15
        guard let (data, response) = try? await URLSession.shared.data(for: request),
              let http = response as? HTTPURLResponse,
              (200..<300).contains(http.statusCode),
              data.count <= 2 * 1024 * 1024 else {
            return nil
        }
        return await Task.detached(priority: .userInitiated) {
            AvatarPhoto.storable(data)
        }.value
    }
}
