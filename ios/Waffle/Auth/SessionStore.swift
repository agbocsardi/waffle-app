import Foundation
import Synchronization
import WaffleCore

/// The stored account session (spec/oauth.md §6): tokens, the DPoP nonce, and
/// the *handle* of the DPoP key, never key material. There is no handle field,
/// because the core resolves accounts downward (DID to PDS); the app reads the
/// handle from the profile later.
struct StoredSession: Codable, Equatable, Sendable {
    var did: String
    var pdsURL: String
    var issuer: String
    var clientID: String
    var scope: String
    var accessToken: String
    var refreshToken: String
    var expiresAtUnix: Int64
    var dpopNonce: String
    /// Keychain application tag of this session's DPoP key.
    var dpopKeyID: String

    /// Access tokens live under 30 minutes, so a token this close to expiry is
    /// refreshed before it is used rather than after a request fails (§7).
    static let refreshMargin: TimeInterval = 10 * 60

    var expiresAt: Date {
        Date(timeIntervalSince1970: TimeInterval(expiresAtUnix))
    }

    var needsRefresh: Bool {
        expiresAt.timeIntervalSinceNow < Self.refreshMargin
    }

    init(session: MobileSession, dpopKeyID: String) {
        self.did = session.did
        self.pdsURL = session.pdsurl
        self.issuer = session.issuer
        self.clientID = session.clientID
        self.scope = session.scope
        self.accessToken = session.accessToken
        self.refreshToken = session.refreshToken
        self.expiresAtUnix = session.expiresAtUnix
        self.dpopNonce = session.dPoPNonce
        self.dpopKeyID = dpopKeyID
    }

    /// The form the core's `Refresh` takes. Called on the auth actor only, so the
    /// non-Sendable core type never crosses an isolation boundary.
    func coreSession() -> MobileSession {
        let session = MobileSession()
        session.did = did
        session.pdsurl = pdsURL
        session.issuer = issuer
        session.clientID = clientID
        session.scope = scope
        session.accessToken = accessToken
        session.refreshToken = refreshToken
        session.expiresAtUnix = expiresAtUnix
        session.dPoPNonce = dpopNonce
        return session
    }
}

/// The session record in the Keychain: one generic-password item, this device
/// only, never synced.
enum SessionStore {
    static let service = "app.waffle.session"
    static let account = "current"

    /// Returns the stored session, or nil if there is none. A record that no
    /// longer decodes is deleted rather than left to fail every launch.
    static func load() throws -> StoredSession? {
        guard let data = try Keychain.data(service: service, account: account) else {
            return nil
        }
        do {
            return try JSONDecoder().decode(StoredSession.self, from: data)
        } catch {
            try? delete()
            return nil
        }
    }

    static func save(_ session: StoredSession) throws {
        try Keychain.set(JSONEncoder().encode(session), service: service, account: account)
    }

    static func delete() throws {
        try Keychain.delete(service: service, account: account)
    }
}

/// The sign-in state that has to survive the trip through the system browser:
/// the core's opaque login blob and the DPoP key handle. It never holds key
/// material and is single-use (spec/oauth.md §4, steps 5 and 7).
struct PendingLogin: Codable, Equatable, Sendable {
    var storedState: Data
    var keyID: String
}

/// One pending sign-in at a time. `take()` reads and deletes in one step, so a
/// replayed callback cannot reuse the stored state.
enum PendingLoginStore {
    static let service = "app.waffle.login"
    static let account = "pending"

    static func save(_ login: PendingLogin) throws {
        try Keychain.set(JSONEncoder().encode(login), service: service, account: account)
    }

    static func take() throws -> PendingLogin? {
        guard let data = try Keychain.data(service: service, account: account) else {
            return nil
        }
        try Keychain.delete(service: service, account: account)
        return try? JSONDecoder().decode(PendingLogin.self, from: data)
    }

    static func delete() throws {
        try Keychain.delete(service: service, account: account)
    }
}

/// Serializes Keychain session activation, persistence of coordinator-reported
/// rotations, and deletion behind a monotonic account generation so a slow or
/// out-of-order callback can never overwrite a newer token, resurrect a
/// signed-out session, or clobber a newly signed-in account. It is not a token
/// refresh authority: the shared Go SessionCoordinator refreshes tokens.
///
/// Operations are synchronous and Mutex-serialized so the Go coordinator's
/// `SessionChanged` listener can durably persist a rotated single-use refresh
/// token before the core returns, while sign-out/account-switch operations in
/// the app serialize against the same critical section.
final class SessionAuthority: Sendable {
    static let shared = SessionAuthority()

    private struct State {
        var generation: UInt64 = 0
        var activeDID: String?
    }

    private let state = Mutex(State())

    var generation: UInt64 {
        state.withLock { $0.generation }
    }

    var activeDID: String? {
        state.withLock { $0.activeDID }
    }

    /// Loads the stored session at launch and assigns it a fresh generation.
    func loadAndActivate() throws -> (session: StoredSession, generation: UInt64)? {
        let outcome: Result<(session: StoredSession, generation: UInt64)?, Error> = state.withLock { state in
            do {
                guard let stored = try SessionStore.load() else {
                    state.generation &+= 1
                    state.activeDID = nil
                    return .success(nil)
                }
                state.generation &+= 1
                state.activeDID = stored.did
                return .success((stored, state.generation))
            } catch {
                return .failure(error)
            }
        }
        return try outcome.get()
    }

    /// Saves a newly signed-in session and advances the generation atomically
    /// so any stale operations from a previous session are invalidated.
    @discardableResult
    func activateNewSignIn(_ session: StoredSession) throws -> UInt64 {
        let outcome: Result<UInt64, Error> = state.withLock { state in
            do {
                try SessionStore.save(session)
            } catch {
                return .failure(error)
            }
            state.generation &+= 1
            state.activeDID = session.did
            return .success(state.generation)
        }
        return try outcome.get()
    }

    /// Persists a token rotation only if `expectedGeneration` and `session.did`
    /// still match the active account, and `isCurrent` confirms the session is
    /// still the coordinator's latest rotation. The freshness check runs inside
    /// the same serialized critical section as the Keychain write so an
    /// out-of-order callback for an already-spent refresh token can never
    /// overwrite a newer rotation. Never reactivates a signed-out session or
    /// overwrites a different account. Returns false when stale/superseded.
    @discardableResult
    func persistRotation(
        _ session: StoredSession,
        expectedGeneration: UInt64,
        isCurrent: @escaping @Sendable (StoredSession) -> Bool = { _ in true }
    ) throws -> Bool {
        let outcome: Result<Bool, Error> = state.withLock { state in
            guard expectedGeneration == state.generation, state.activeDID == session.did else {
                return .success(false)
            }
            guard isCurrent(session) else {
                return .success(false)
            }
            do {
                try SessionStore.save(session)
                return .success(true)
            } catch {
                return .failure(error)
            }
        }
        return try outcome.get()
    }

    /// Invalidates the current generation and deletes the stored session record.
    func deactivate() throws {
        let outcome: Result<Void, Error> = state.withLock { state in
            state.generation &+= 1
            state.activeDID = nil
            do {
                try SessionStore.delete()
                return .success(())
            } catch {
                return .failure(error)
            }
        }
        try outcome.get()
    }
}
