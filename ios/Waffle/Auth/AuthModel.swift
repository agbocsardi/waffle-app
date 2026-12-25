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

/// The app's sign-in state: which account is signed in, its monotonic session
/// generation, what the user typed, and the inline status line.
@MainActor
@Observable
final class AuthModel {
    private(set) var session: StoredSession?
    /// Monotonic generation from `SessionAuthority`; guards all async rotations
    /// and sign-out transitions so stale tasks can never resurrect an old account.
    private(set) var sessionGeneration: UInt64 = 0
    private(set) var isBusy = false
    private(set) var status: String?
    var input = ""

    private let service = AuthService()
    private let browser = OAuthBrowser()
    private let authority: SessionAuthority
    private var isSigningOut = false

    /// True once a launch has looked for a stored session, so the sign-in screen
    /// does not flash while the Keychain is read.
    private(set) var hasLoaded = false

    init(authority: SessionAuthority = .shared) {
        self.authority = authority
    }

    /// Runs on launch: loads the stored session and refreshes it BEFORE starting
    /// live Go clients (`onStored`) when near expiry, so `AuthService.refresh`
    /// never races with `WaffleClient.sync` on a single-use refresh token.
    func load(onStored: @escaping @MainActor () async -> Void = {}) async {
        defer { hasLoaded = true }
        await readStored()
        if let current = session, current.needsRefresh {
            await refresh(current)
        }
        await onStored()
    }

    private func readStored() async {
        do {
            if let loaded = try await authority.loadAndActivate() {
                session = loaded.session
                sessionGeneration = loaded.generation
            } else {
                session = nil
                sessionGeneration = await authority.generation
            }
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
            let completed = try await service.completeLogin(callbackURL: callbackURL.absoluteString)
            let gen: UInt64
            do {
                gen = try await authority.activateNewSignIn(completed)
            } catch {
                try? KeychainSigner.delete(keyID: completed.dpopKeyID)
                throw AuthError.failed(error.localizedDescription)
            }
            session = completed
            sessionGeneration = gen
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

    /// Signs out in strict order (single-flight): `beforeCleanup` (e.g.
    /// `store.stop()`) stops live Go clients, background uploads and reminders
    /// FIRST; only then are Keychain credentials and the account's cache
    /// directory removed.
    func signOut(beforeCleanup: @MainActor () async -> Void = {}) async {
        guard !isSigningOut else { return }
        let current = session
        let expectedGen = sessionGeneration
        isSigningOut = true
        isBusy = true
        defer {
            isSigningOut = false
            isBusy = false
        }

        await beforeCleanup()
        guard sessionGeneration == expectedGen else { return }
        try? await authority.deactivate()
        sessionGeneration = await authority.generation
        await service.signOut(current)
        if let did = current?.did {
            AccountStorage.clearCache(forDID: did)
        }
        session = nil
        status = nil
    }

    /// Returns a fresh session for one-shot PDS calls (such as `ProfileClient.SaveProfile`),
    /// refreshing through `AuthService` if near expiry and persisting strictly
    /// through `SessionAuthority.persistRotation` with generation checks.
    func freshSessionForRequest() async throws -> (session: StoredSession, rotated: Bool) {
        guard let current = session else {
            throw AuthError.reauthRequired
        }
        let expectedGen = sessionGeneration
        if !current.needsRefresh {
            return (current, false)
        }
        let refreshed = try await service.refresh(current)
        guard sessionGeneration == expectedGen, session?.did == current.did else {
            throw CancellationError()
        }
        let persisted = try await authority.persistRotation(refreshed, expectedGeneration: expectedGen)
        guard persisted, sessionGeneration == expectedGen, session?.did == refreshed.did else {
            throw CancellationError()
        }
        session = refreshed
        return (refreshed, true)
    }

    /// Applies a token rotation reported by a core `Listener.sessionChanged`
    /// callback. Persists through the serialized `SessionAuthority` actor with
    /// generation + DID checks so stale rotations are dropped safely.
    func applyRotatedSession(_ updated: StoredSession, generation: UInt64) async {
        guard sessionGeneration == generation, session?.did == updated.did else { return }
        if session != updated {
            session = updated
        }
        _ = try? await authority.persistRotation(updated, expectedGeneration: generation)
    }

    /// Handles a definitive session rejection reported by sync, playback,
    /// profile or upload calls (single-flight per generation): stops live
    /// clients first, then drops the dead session and clears the account cache.
    func handleReauthRequired(
        message: String = AuthError.reauthRequired.localizedDescription,
        expectedGeneration: UInt64? = nil,
        beforeCleanup: @MainActor () async -> Void = {}
    ) async {
        guard !isSigningOut, let current = session else { return }
        let targetGen = expectedGeneration ?? sessionGeneration
        guard sessionGeneration == targetGen else { return }

        isSigningOut = true
        defer { isSigningOut = false }

        await beforeCleanup()
        guard sessionGeneration == targetGen, session?.did == current.did else { return }
        try? await authority.deactivate()
        sessionGeneration = await authority.generation
        await service.signOut(current)
        AccountStorage.clearCache(forDID: current.did)
        session = nil
        status = message
    }

    /// Rotates the tokens of `current` during launch. Persists strictly through
    /// `SessionAuthority.persistRotation` so sign-out can never be resurrected.
    private func refresh(_ current: StoredSession) async {
        let expectedGen = sessionGeneration
        isBusy = true
        defer { isBusy = false }

        do {
            let refreshed = try await service.refresh(current)
            guard sessionGeneration == expectedGen, session?.did == current.did else { return }
            let persisted = try await authority.persistRotation(refreshed, expectedGeneration: expectedGen)
            guard persisted, sessionGeneration == expectedGen else { return }
            session = refreshed
            status = nil
        } catch {
            guard sessionGeneration == expectedGen else { return }
            if let failure = error as? AuthError, failure == .reauthRequired || failure == .keyUnavailable {
                try? await authority.deactivate()
                sessionGeneration = await authority.generation
                await service.signOut(current)
                AccountStorage.clearCache(forDID: current.did)
                session = nil
                status = failure.localizedDescription
            } else {
                status = "Couldn't refresh your session. It will retry next launch."
            }
        }
    }
}
