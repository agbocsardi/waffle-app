import Foundation
import Testing
import WaffleCore
@testable import Waffle

/// The stored record (§6) and the pending sign-in blob (§4, steps 5 and 7).
@Suite(.serialized)
struct SessionStoreTests {
    private func sampleSession(expiresIn: TimeInterval = 3600) -> StoredSession {
        let session = MobileSession()
        session.did = "did:plc:z72i7hdynmk6r22z27h6tvur"
        session.pdsurl = "https://staging.bsky.app"
        session.issuer = "https://bsky.social"
        session.clientID = OAuthConfig.clientID
        session.scope = "atproto transition:generic"
        session.accessToken = "access–token"
        session.refreshToken = "refresh–token"
        session.expiresAtUnix = Int64(Date().addingTimeInterval(expiresIn).timeIntervalSince1970)
        session.dPoPNonce = "nonce-value"
        return StoredSession(session: session, dpopKeyID: "app.waffle.dpop.sample")
    }

    @Test func roundTripsThroughTheKeychain() throws {
        try SessionStore.delete()
        #expect(try SessionStore.load() == nil)

        let session = sampleSession()
        try SessionStore.save(session)

        #expect(try SessionStore.load() == session)
        #expect(try SessionStore.load()?.scope == "atproto transition:generic")
        #expect(try SessionStore.load()?.dpopKeyID == "app.waffle.dpop.sample")
    }

    @Test func savingAgainReplacesTheRecord() throws {
        try SessionStore.delete()
        try SessionStore.save(sampleSession())
        var rotated = sampleSession()
        rotated.refreshToken = "rotated"
        try SessionStore.save(rotated)

        #expect(try SessionStore.load() == rotated)
    }

    @Test func deletesTheRecord() throws {
        try SessionStore.save(sampleSession())
        try SessionStore.delete()
        #expect(try SessionStore.load() == nil)
        // Sign-out runs the delete even when there is nothing stored.
        try SessionStore.delete()
    }

    @Test func dropsARecordItCannotDecode() throws {
        try Keychain.set(Data("not a session".utf8), service: SessionStore.service, account: SessionStore.account)

        #expect(try SessionStore.load() == nil)
        #expect(try Keychain.data(service: SessionStore.service, account: SessionStore.account) == nil)
    }

    @Test func refreshesBeforeTheTokenExpires() {
        #expect(!sampleSession(expiresIn: 3600).needsRefresh)
        #expect(sampleSession(expiresIn: 60).needsRefresh)
        #expect(sampleSession(expiresIn: -60).needsRefresh)
    }

    @Test func pendingLoginIsSingleUse() throws {
        try PendingLoginStore.delete()
        #expect(try PendingLoginStore.take() == nil)

        let pending = PendingLogin(storedState: Data("state-blob".utf8), keyID: "app.waffle.dpop.key")
        try PendingLoginStore.save(pending)

        // Reading it consumes it: a replayed callback finds nothing.
        #expect(try PendingLoginStore.take() == pending)
        #expect(try PendingLoginStore.take() == nil)
    }

    @Test func pendingLoginSurvivesTheBrowserTrip() throws {
        let pending = PendingLogin(storedState: Data("state-blob".utf8), keyID: "app.waffle.dpop.key")
        try PendingLoginStore.save(pending)

        // A fresh read, as a second process would do after the browser returns.
        let stored = try #require(try Keychain.data(service: PendingLoginStore.service, account: PendingLoginStore.account))
        #expect(try JSONDecoder().decode(PendingLogin.self, from: stored) == pending)
        try PendingLoginStore.delete()
    }
}
