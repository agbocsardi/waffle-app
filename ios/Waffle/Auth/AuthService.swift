import Foundation
import WaffleCore

/// A sign-in or refresh failure to show inline on the sign-in or signed-in
/// screen.
enum AuthError: Error, LocalizedError, Sendable, Equatable {
    /// The session is definitively dead: sign out and show the sign-in screen
    /// (spec/oauth.md §7).
    case reauthRequired
    /// The DPoP key for this session is gone, so its tokens cannot be used.
    case keyUnavailable
    /// No sign-in was pending, so a callback cannot be completed.
    case missingPendingLogin
    /// A core or Keychain failure, shown as text.
    case failed(String)

    /// Classifies an error thrown by a core call. Only such an error carries a
    /// Go error for `MobileIsReauthRequired` to inspect; a Foundation error from
    /// app code would always report "transient". Callers must not hand it
    /// anything else.
    static func from(_ error: Error) -> AuthError {
        let nsError = error as NSError
        if MobileIsReauthRequired(nsError) {
            return .reauthRequired
        }
        return .failed(nsError.localizedDescription)
    }

    var errorDescription: String? {
        switch self {
        case .reauthRequired:
            "Your session expired. Sign in again."
        case .keyUnavailable:
            "The DPoP key for this session is missing. Sign in again."
        case .missingPendingLogin:
            "This sign-in is no longer pending. Start again."
        case let .failed(message):
            message
        }
    }
}

/// Owns the core OAuth client and every Keychain write.
///
/// Everything here runs off the main actor because every core call blocks on
/// the network (up to 60 s to sign in, 30 s to refresh), and the actor is what
/// serialises refresh: refresh tokens rotate and are single-use, so exactly one
/// refresh may be in flight per session (spec/oauth.md §7).
actor AuthService {
    private var client: MobileOAuthClient?

    private func oauthClient() throws -> MobileOAuthClient {
        if let client {
            return client
        }
        var error: NSError?
        guard let created = MobileNewOAuthClient(OAuthConfig.clientID, OAuthConfig.redirectURI, &error) else {
            throw AuthError.failed(error?.localizedDescription ?? "Could not create the OAuth client.")
        }
        client = created
        return created
    }

    /// Creates the per-login DPoP key, asks the core to prepare the
    /// authorization request, and persists the pending login before the browser
    /// opens. Returns the URL for ASWebAuthenticationSession.
    func startLogin(input: String) throws -> URL {
        let client = try oauthClient()
        let signer: KeychainSigner
        do {
            signer = try KeychainSigner.create()
        } catch {
            throw AuthError.failed(error.localizedDescription)
        }

        let start: MobileLoginStart
        do {
            start = try client.startLogin(input, signer: signer)
        } catch {
            // A failed start must not leave a key or pending state behind.
            try? KeychainSigner.delete(keyID: signer.keyID)
            throw AuthError.from(error)
        }

        guard let storedState = start.storedState, let url = URL(string: start.authorizeURL) else {
            try? KeychainSigner.delete(keyID: signer.keyID)
            throw AuthError.failed("The core returned no authorize URL.")
        }

        do {
            try PendingLoginStore.save(PendingLogin(storedState: storedState, keyID: signer.keyID))
        } catch {
            try? KeychainSigner.delete(keyID: signer.keyID)
            throw AuthError.failed(error.localizedDescription)
        }
        return url
    }

    /// Finishes the sign-in the browser just completed, and stores the session
    /// before returning so the tokens survive a crash right after sign-in.
    func completeLogin(callbackURL: String) throws -> StoredSession {
        let client = try oauthClient()
        let pending: PendingLogin?
        do {
            pending = try PendingLoginStore.take()
        } catch {
            throw AuthError.failed(error.localizedDescription)
        }
        guard let pending else {
            throw AuthError.missingPendingLogin
        }
        guard let signer = try? KeychainSigner.load(keyID: pending.keyID) else {
            throw AuthError.keyUnavailable
        }

        let session: MobileSession
        do {
            session = try client.completeLogin(callbackURL, storedState: pending.storedState, signer: signer)
        } catch {
            // The pending state is spent, so the key has no session left to
            // belong to.
            try? KeychainSigner.delete(keyID: pending.keyID)
            throw AuthError.from(error)
        }

        let stored = StoredSession(session: session, dpopKeyID: pending.keyID)
        do {
            try SessionStore.save(stored)
        } catch {
            throw AuthError.failed(error.localizedDescription)
        }
        return stored
    }

    /// Rotates the session's tokens and persists the rotated record before
    /// returning, so a crash cannot leave the app holding a dead refresh token.
    func refresh(_ session: StoredSession) throws -> StoredSession {
        let client = try oauthClient()
        guard let signer = try? KeychainSigner.load(keyID: session.dpopKeyID) else {
            throw AuthError.keyUnavailable
        }

        let refreshed: MobileSession
        do {
            refreshed = try client.refresh(session.coreSession(), signer: signer)
        } catch {
            throw AuthError.from(error)
        }

        let stored = StoredSession(session: refreshed, dpopKeyID: session.dpopKeyID)
        do {
            try SessionStore.save(stored)
        } catch {
            throw AuthError.failed(error.localizedDescription)
        }
        return stored
    }

    /// Sign-out in the order §8 requires: the session record, then the DPoP key,
    /// then in-memory state (the caller drops it).
    func signOut(_ session: StoredSession?) {
        try? SessionStore.delete()
        if let keyID = session?.dpopKeyID {
            try? KeychainSigner.delete(keyID: keyID)
        }
        try? PendingLoginStore.delete()
    }

    /// Cleans up a sign-in the user abandoned in the browser: there is no
    /// session to keep and no callback coming.
    func abandonLogin() {
        if let pending = try? PendingLoginStore.take() {
            try? KeychainSigner.delete(keyID: pending.keyID)
        }
    }
}
