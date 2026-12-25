import AuthenticationServices
import Foundation
import SwiftUI
import UIKit

/// The system-browser half of sign-in: one ASWebAuthenticationSession per
/// attempt, watching for the app's custom-scheme callback.
@MainActor
final class OAuthBrowser: NSObject, ASWebAuthenticationPresentationContextProviding {
    private var session: ASWebAuthenticationSession?

    /// Opens the authorize URL and returns the callback URL the authorization
    /// server redirected to. Throws `OAuthBrowserError.cancelled` when the user
    /// dismisses the sheet, which is normal feedback, not a failure.
    func authenticate(url: URL) async throws -> URL {
        try await withCheckedThrowingContinuation { continuation in
            let session = ASWebAuthenticationSession(
                url: url,
                callbackURLScheme: OAuthConfig.callbackScheme
            ) { [weak self] callbackURL, error in
                // The completion handler is documented to run on the main
                // thread; the compiler cannot see that.
                MainActor.assumeIsolated {
                    self?.session = nil
                    if let error {
                        continuation.resume(throwing: OAuthBrowserError.wrapping(error))
                    } else if let callbackURL {
                        continuation.resume(returning: callbackURL)
                    } else {
                        continuation.resume(throwing: OAuthBrowserError.noCallback)
                    }
                }
            }
            session.presentationContextProvider = self
            // Off, so an existing PDS login session in the browser is reused
            // (spec/oauth.md §3).
            session.prefersEphemeralWebBrowserSession = false
            self.session = session

            guard session.start() else {
                self.session = nil
                continuation.resume(throwing: OAuthBrowserError.couldNotStart)
                return
            }
        }
    }

    func presentationAnchor(for session: ASWebAuthenticationSession) -> ASPresentationAnchor {
        UIApplication.shared.connectedScenes
            .compactMap { $0 as? UIWindowScene }
            .flatMap(\.windows)
            .first { $0.isKeyWindow } ?? ASPresentationAnchor()
    }
}

/// Browser failures, split out so a cancellation is not shown as an error.
enum OAuthBrowserError: Error, LocalizedError, Equatable {
    case cancelled
    case couldNotStart
    case noCallback
    case failed(String)

    static func wrapping(_ error: Error) -> OAuthBrowserError {
        let nsError = error as NSError
        if nsError.domain == ASWebAuthenticationSessionError.errorDomain,
           nsError.code == ASWebAuthenticationSessionError.canceledLogin.rawValue {
            return .cancelled
        }
        return .failed(nsError.localizedDescription)
    }

    var errorDescription: String? {
        switch self {
        case .cancelled:
            "Sign-in cancelled."
        case .couldNotStart:
            "Could not open the sign-in browser."
        case .noCallback:
            "The browser returned no callback."
        case let .failed(message):
            message
        }
    }
}

/// The app's sign-in state: which account is signed in, what the user typed,
/// and the one inline status line that replaces alerts.
@MainActor
@Observable
final class AuthModel {
    private(set) var session: StoredSession?
    private(set) var isBusy = false
    private(set) var status: String?
    var input = ""

    private let service = AuthService()
    private let browser = OAuthBrowser()

    /// True once a launch has looked for a stored session, so the sign-in screen
    /// does not flash while the Keychain is read.
    private(set) var hasLoaded = false

    /// Runs on launch: loads the stored session and refreshes it when it is near
    /// expiry, so the first real request does not fail on an expired token (§7).
    /// `onStored` runs as soon as the Keychain has answered, before any
    /// refresh, so the screens can start loading without waiting on the network.
    func load(onStored: @escaping @MainActor () async -> Void = {}) async {
        defer { hasLoaded = true }
        await readStored()
        let stored = Task { await onStored() }
        if let current = session, current.needsRefresh {
            await refresh(current)
        }
        await stored.value
    }

    private func readStored() async {
        do {
            // A Keychain read is a round trip to securityd: off the main
            // thread, so the first frames are not held up by it.
            session = try await Task.detached(priority: .userInitiated) {
                try SessionStore.load()
            }.value
        } catch {
            session = nil
            status = error.localizedDescription
        }
    }

    func signIn() async {
        let account = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !account.isEmpty else {
            status = "Enter your handle, DID, or PDS host."
            return
        }

        isBusy = true
        defer { isBusy = false }

        do {
            status = "Contacting your PDS…"
            let authorizeURL = try await service.startLogin(input: account)

            status = "Approve Waffle in the browser…"
            let callbackURL = try await browser.authenticate(url: authorizeURL)

            status = "Finishing sign-in…"
            session = try await service.completeLogin(callbackURL: callbackURL.absoluteString)
            status = nil
            input = ""
        } catch OAuthBrowserError.cancelled {
            await service.abandonLogin()
            status = OAuthBrowserError.cancelled.localizedDescription
        } catch {
            await service.abandonLogin()
            status = error.localizedDescription
        }
    }

    func signOut() async {
        let current = session
        isBusy = true
        defer { isBusy = false }
        await service.signOut(current)
        if let did = current?.did {
            AccountStorage.clearCache(forDID: did)
        }
        session = nil
        status = nil
    }

    /// Applies a token rotation reported by a core `Listener.sessionChanged`
    /// callback. Persists to Keychain off the main actor only if the account is
    /// still active.
    func applyRotatedSession(_ updated: StoredSession) {
        guard session?.did == updated.did, session != updated else { return }
        session = updated
        Task.detached(priority: .utility) {
            try? SessionStore.save(updated)
        }
    }

    /// Handles a definitive session rejection reported by sync, playback,
    /// profile or upload calls: drops the dead session and returns to sign-in.
    func handleReauthRequired(message: String = AuthError.reauthRequired.localizedDescription) async {
        guard let current = session else { return }
        await service.signOut(current)
        AccountStorage.clearCache(forDID: current.did)
        session = nil
        status = message
    }

    /// Rotates the tokens of `current`. A rejected session signs out; anything
    /// else keeps the session and says so inline, because only a definitively
    /// dead grant may cost the user their tokens (§7).
    private func refresh(_ current: StoredSession) async {
        isBusy = true
        defer { isBusy = false }

        do {
            session = try await service.refresh(current)
            status = nil
        } catch {
            // A rejected grant, or a session whose key is gone, cannot be
            // repaired: sign out and show the sign-in screen.
            if let failure = error as? AuthError, failure == .reauthRequired || failure == .keyUnavailable {
                await service.signOut(current)
                session = nil
                status = failure.localizedDescription
            } else {
                status = "Couldn't refresh your session. It will retry next launch."
            }
        }
    }
}
