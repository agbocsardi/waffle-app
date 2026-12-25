import Foundation
import WaffleCore

/// Sendable handle to the one Go `MobileSessionCoordinator` for a signed-in
/// account. The coordinator owns OAuth refresh serialization and the shared
/// DPoP prover; the Swift store, background uploader and coordinated profile
/// save all go through this single object.
struct CoordinatorHandle: @unchecked Sendable {
    let raw: MobileSessionCoordinator
    let dpopKeyID: String

    /// The coordinator's current in-memory session projected to the app type.
    func currentSession() -> StoredSession? {
        guard let session = raw.session() else { return nil }
        return StoredSession(session: session, dpopKeyID: dpopKeyID)
    }

    /// Adopts an externally rotated session only if the coordinator's current
    /// refresh token matches `expectedRefreshToken` (CAS-safe).
    func updateSessionCAS(expectedRefreshToken: String, next: StoredSession) throws -> Bool {
        guard next.dpopKeyID == dpopKeyID else { return false }
        var adopted = ObjCBool(false)
        try raw.updateSession(
            expectedRefreshToken,
            next: next.coreSession(),
            ret0_: &adopted
        )
        return adopted.boolValue
    }

    func close() {
        raw.close()
    }
}

/// Classification of core errors, injectable so coordinator state machines can
/// be tested with controllable fakes while production always uses the Go core's
/// exported sentinel checks.
struct CoreErrorClassifier: Sendable {
    let isReauthRequired: @Sendable (Error) -> Bool
    let isUploadRetryable: @Sendable (Error) -> Bool
    let isGroupHostRequired: @Sendable (Error) -> Bool

    init(
        isReauthRequired: @escaping @Sendable (Error) -> Bool,
        isUploadRetryable: @escaping @Sendable (Error) -> Bool,
        isGroupHostRequired: @escaping @Sendable (Error) -> Bool = {
            MobileIsGroupHostRequired($0 as NSError)
        }
    ) {
        self.isReauthRequired = isReauthRequired
        self.isUploadRetryable = isUploadRetryable
        self.isGroupHostRequired = isGroupHostRequired
    }

    static let live = CoreErrorClassifier(
        isReauthRequired: { MobileIsReauthRequired($0 as NSError) },
        isUploadRetryable: { MobileIsUploadRetryable($0 as NSError) },
        isGroupHostRequired: { MobileIsGroupHostRequired($0 as NSError) }
    )

    /// The core exposes no `IsNotFound` Go helper. `FetchKeyBackup` wraps
    /// `spaces.ErrNotFound` with that exact phrase; classify conservatively so
    /// any other failure fails closed instead of creating a fresh key identity.
    static func isKeyBackupNotFound(_ error: Error) -> Bool {
        let nsError = error as NSError
        var candidates = [nsError.localizedDescription]
        if let underlying = nsError.userInfo[NSUnderlyingErrorKey] as? NSError {
            candidates.append(underlying.localizedDescription)
        }
        return candidates.contains { text in
            let lower = text.lowercased()
            return lower.contains("keybackup") && lower.contains("not found")
        }
    }
}

/// Identifies the account/lifecycle that started an asynchronous remote-media
/// operation so a late error cannot sign out a newer account.
struct RemotePlaybackContext: Equatable, Sendable {
    let viewerDID: String
    let lifecycleGeneration: UInt64
    let sessionGeneration: UInt64

    func matches(viewerDID: String, lifecycleGeneration: UInt64, sessionGeneration: UInt64) -> Bool {
        self.viewerDID == viewerDID
            && self.lifecycleGeneration == lifecycleGeneration
            && self.sessionGeneration == sessionGeneration
    }
}
