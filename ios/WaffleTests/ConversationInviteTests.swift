import Foundation
import Testing
import UserNotifications
import WaffleCore
@testable import Waffle

@Suite(.serialized)
struct ConversationInviteTests {
    // MARK: - Fixtures

    private func tempRoot() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-invites-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func storedSession(did: String, keyID: String) -> StoredSession {
        let raw = MobileSession()
        raw.did = did
        raw.pdsurl = "https://pds.invalid"
        raw.issuer = "https://pds.invalid"
        raw.clientID = OAuthConfig.clientID
        raw.scope = "atproto transition:generic"
        raw.accessToken = "access-token"
        raw.refreshToken = "refresh-token"
        raw.expiresAtUnix = Int64(Date().addingTimeInterval(3600).timeIntervalSince1970)
        raw.dPoPNonce = "nonce-1"
        return StoredSession(session: raw, dpopKeyID: keyID)
    }

    private func makeConversation(
        id: String,
        kind: Conversation.Kind = .direct,
        title: String = "Bob",
        memberDID: String = "did:plc:bob"
    ) -> Conversation {
        let member = Person(
            id: memberDID,
            name: "Bob",
            handle: "bob.bsky.social",
            timeZoneID: "UTC",
            colorHex: 0x112233
        )
        return Conversation(
            id: id,
            kind: kind,
            title: title,
            members: [member],
            daysMask: 1,
            since: Date(timeIntervalSince1970: 1_767_225_600),
            latest: nil
        )
    }

    private func makeSnapshot(sequence: Int, conversations: [Conversation]) -> WaffleCore.Snapshot {
        WaffleCore.Snapshot(
            sequence: sequence,
            readAt: Date(timeIntervalSince1970: 1_800_000_000),
            timeZoneID: "UTC",
            today: TodayData(newWaffles: [], yourTurn: [], quiet: true, nextDue: nil, recent: []),
            unseen: [:],
            conversations: conversations,
            details: [:]
        )
    }

    private func makeResult(
        _ conversation: Conversation,
        sequence: Int,
        conversations: [Conversation]? = nil
    ) -> ConversationInvitationResult {
        ConversationInvitationResult(
            conversation: conversation,
            snapshot: makeSnapshot(sequence: sequence, conversations: conversations ?? [conversation])
        )
    }

    @MainActor
    private func withLiveInviteStore(
        backend: FakeConversationInvitationBackend,
        reauth: ReauthLog,
        _ body: @MainActor (WaffleStore, String) async throws -> Void
    ) async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.invites.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        let did = "did:plc:invite-\(UUID().uuidString)"
        let signer = try KeychainSigner.create(kind: .software)
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
            try? KeychainSigner.delete(keyID: signer.keyID)
            try? KeyringStore.delete(forDID: did)
        }
        let store = WaffleStore(
            preferences: Preferences(defaults: defaults),
            rootCacheDir: root,
            reminderScheduler: ReminderScheduler(center: InviteTestReminderCenter()),
            groupHost: nil,
            errorClassifier: CoreErrorClassifier(
                isReauthRequired: { ($0 as? FakeInviteError) == .reauth },
                isUploadRetryable: { _ in false },
                isGroupHostRequired: { _ in false }
            ),
            keyBackendFactory: { _, _ in InviteTestKeyBackend() },
            conversationBackend: backend
        )
        await store.startLive(
            session: storedSession(did: did, keyID: signer.keyID),
            sessionGeneration: 1,
            onSessionRotated: { _, _ in },
            onReauthRequired: { message in await reauth.record(did, message: message) }
        )
        do {
            try await body(store, did)
        } catch {
            await store.stop()
            throw error
        }
        await store.stop()
    }

    // MARK: - Input normalization

    @Test func inputNormalizationTrimsHandlesAndExtractsInviteLinks() {
        #expect(ConversationInviteInput.handleOrDID("  @alice.bsky.social \n") == "alice.bsky.social")
        #expect(ConversationInviteInput.handleOrDID("@did:plc:alice") == "did:plc:alice")
        #expect(ConversationInviteInput.handleOrDID("did:plc:alice") == "did:plc:alice")
        #expect(ConversationInviteInput.handleOrDID("   ") == nil)
        #expect(ConversationInviteInput.handleOrDID(" @ ") == nil)
        #expect(ConversationInviteInput.handleOrDID("alice bob") == nil)

        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7x2ab3cd4ef"
        #expect(ConversationInviteInput.conversationURI("  \(uri)  ") == uri)
        #expect(ConversationInviteInput.conversationURI("Join my Sippy conversation: <\(uri)>.") == uri)
        #expect(ConversationInviteInput.conversationURI("\(uri), please") == uri)
        #expect(ConversationInviteInput.conversationURI("   ") == nil)
        #expect(ConversationInviteInput.conversationURI("alice.bsky.social") == nil)
        // Anything starting with at:// is passed through so the core performs
        // the authoritative conversation-space validation.
        #expect(ConversationInviteInput.conversationURI("at://not-a-space") == "at://not-a-space")
    }

    // MARK: - Start direct

    @Test @MainActor func startDirectNormalizesHandleAndOpensReturnedConversation() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7start00001"
        let conversation = makeConversation(id: uri)
        await backend.expectStart(.success(makeResult(conversation, sequence: 10)))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let outcome = await store.startDirect(handleOrDID: "  @bob.bsky.social  ")

            #expect(outcome == .opened(conversation))
            #expect(
                await backend.startCalls()
                    == [InviteStartCall(viewerDID: did, handleOrDID: "bob.bsky.social")]
            )
            #expect(store.conversations == [conversation])
            #expect(await reauth.messages(for: did).isEmpty)
        }
    }

    @Test @MainActor func startDirectReusesExistingConversationWithoutDuplicates() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7existing01"
        let conversation = makeConversation(id: uri)
        await backend.expectStart(.success(makeResult(conversation, sequence: 10)))
        await backend.expectStart(.success(makeResult(conversation, sequence: 11)))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let first = await store.startDirect(handleOrDID: "bob.bsky.social")
            let second = await store.startDirect(handleOrDID: "@did:plc:bob")

            #expect(first == .opened(conversation))
            #expect(second == .opened(conversation))
            #expect(
                await backend.startCalls()
                    == [
                        InviteStartCall(viewerDID: did, handleOrDID: "bob.bsky.social"),
                        InviteStartCall(viewerDID: did, handleOrDID: "did:plc:bob"),
                    ]
            )
            #expect(store.conversations.count == 1)
            #expect(store.conversations.first?.id == uri)
        }
    }

    @Test @MainActor func startDirectPreservesBackendErrorWithoutMutation() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        await backend.expectStart(.failure(.message("PDS rejected: handle not found")))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let outcome = await store.startDirect(handleOrDID: "nobody.invalid")

            #expect(outcome == .failed("PDS rejected: handle not found"))
            #expect(store.conversations.isEmpty)
            #expect(store.details.isEmpty)
            #expect(await reauth.messages(for: did).isEmpty)
        }
    }

    @Test @MainActor func startDirectRejectsBlankInputWithoutCallingBackend() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, _ in
            let blank = await store.startDirect(handleOrDID: "   ")
            let withSpace = await store.startDirect(handleOrDID: "alice bob")

            #expect(blank == .failed(ConversationInviteInput.handleHint))
            #expect(withSpace == .failed(ConversationInviteInput.handleHint))
            #expect(await backend.startCalls().isEmpty)
            #expect(store.conversations.isEmpty)
        }
    }

    // MARK: - Accept invitation

    @Test @MainActor func acceptInvitationExtractsPastedLinkAndOpensConversation() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7accept0001"
        let conversation = makeConversation(id: uri, kind: .group, title: "Climbing crew")
        await backend.expectAccept(.success(makeResult(conversation, sequence: 10)))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let outcome = await store.acceptInvitation(
                "Join my Sippy conversation: <\(uri)>."
            )

            #expect(outcome == .opened(conversation))
            #expect(
                await backend.acceptCalls()
                    == [InviteAcceptCall(viewerDID: did, conversationID: uri)]
            )
            #expect(store.conversations == [conversation])
            #expect(await reauth.messages(for: did).isEmpty)
        }
    }

    @Test @MainActor func acceptInvitationIsIdempotentAndDoesNotDuplicate() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7accept0002"
        let conversation = makeConversation(id: uri)
        await backend.expectAccept(.success(makeResult(conversation, sequence: 10)))
        await backend.expectAccept(.success(makeResult(conversation, sequence: 11)))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let first = await store.acceptInvitation(uri)
            let second = await store.acceptInvitation("  \(uri)\n")

            #expect(first == .opened(conversation))
            #expect(second == .opened(conversation))
            #expect(
                await backend.acceptCalls()
                    == [
                        InviteAcceptCall(viewerDID: did, conversationID: uri),
                        InviteAcceptCall(viewerDID: did, conversationID: uri),
                    ]
            )
            #expect(store.conversations.count == 1)
            #expect(store.conversations.first?.id == uri)
        }
    }

    @Test @MainActor func acceptInvitationPreservesPermissionDeniedVerbatim() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7denied0001"
        let message = "waffle: not a member of \(uri): permission denied"
        await backend.expectAccept(.failure(.message(message)))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let outcome = await store.acceptInvitation(uri)

            #expect(outcome == .failed(message))
            #expect(store.conversations.isEmpty)
            #expect(store.details.isEmpty)
            #expect(await reauth.messages(for: did).isEmpty)
        }
    }

    @Test @MainActor func acceptInvitationRejectsBlankAndInvalidLinkWithoutCallingBackend() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, _ in
            let blank = await store.acceptInvitation("  ")
            let notALink = await store.acceptInvitation("alice.bsky.social")

            #expect(blank == .failed(ConversationInviteInput.linkHint))
            #expect(notALink == .failed(ConversationInviteInput.linkHint))
            #expect(await backend.acceptCalls().isEmpty)
            #expect(store.conversations.isEmpty)
        }
    }

    // MARK: - Reauth, lifecycle, and non-live fail-closed

    @Test @MainActor func reauthRequiredFromBackendRoutesToCallbackAndPreservesFailure() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7reauth0001"
        await backend.expectStart(.failure(.reauth))
        await backend.expectAccept(.failure(.reauth))

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, did in
            let start = await store.startDirect(handleOrDID: "bob.bsky.social")
            let accept = await store.acceptInvitation(uri)

            let reauthMessage = AuthError.reauthRequired.localizedDescription
            #expect(start == .failed(reauthMessage))
            #expect(accept == .failed(reauthMessage))
            #expect(await reauth.messages(for: did) == [reauthMessage, reauthMessage])
            #expect(store.conversations.isEmpty)
        }
    }

    @Test @MainActor func startDirectDropsStaleResultAfterAccountStops() async throws {
        let backend = FakeConversationInvitationBackend()
        let reauth = ReauthLog()
        let uri = "at://did:plc:alice/space/app.sippy.temp.conversation/3k7stale00001"
        let conversation = makeConversation(id: uri)
        await backend.expectStart(.success(makeResult(conversation, sequence: 10)))
        await backend.armStartBlock()

        try await withLiveInviteStore(backend: backend, reauth: reauth) { store, _ in
            let task = Task { await store.startDirect(handleOrDID: "bob.bsky.social") }
            await backend.waitForStartBlocked()
            await store.stop()
            await backend.releaseStartBlock()
            let outcome = await task.value

            #expect(outcome == .failed("Account changed while starting the conversation."))
            #expect(store.conversations.isEmpty)
        }
    }

    @Test @MainActor func inviteFlowsFailClosedOutsideLiveSession() async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.invites-demo.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        let backend = FakeConversationInvitationBackend()
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
        }
        let store = WaffleStore(
            preferences: Preferences(defaults: defaults),
            rootCacheDir: root,
            reminderScheduler: ReminderScheduler(center: InviteTestReminderCenter()),
            conversationBackend: backend
        )
        await store.startDemo()

        let start = await store.startDirect(handleOrDID: "bob.bsky.social")
        let accept = await store.acceptInvitation(
            "at://did:plc:alice/space/app.sippy.temp.conversation/3k7demo000001"
        )

        #expect(start == .failed("Sign in to start a conversation."))
        #expect(accept == .failed("Sign in to accept an invitation."))
        #expect(await backend.startCalls().isEmpty)
        #expect(await backend.acceptCalls().isEmpty)
        await store.stop()
    }

    // MARK: - Real Go bridge wiring

    @Test func coreInviteBridgePreservesCoreValidationErrors() async throws {
        let root = try tempRoot()
        let did = "did:plc:invitebridge-\(UUID().uuidString)"
        let signer = try KeychainSigner.create(kind: .software)
        defer {
            try? FileManager.default.removeItem(at: root)
            try? KeychainSigner.delete(keyID: signer.keyID)
        }
        let listener = CoreListenerBridge(
            dpopKeyID: signer.keyID,
            onSessionChanged: { _ in },
            onDataChanged: { _ in }
        )
        let core = WaffleCore(rootCacheDir: root)
        _ = try await core.openLive(
            session: storedSession(did: did, keyID: signer.keyID),
            signer: signer,
            keyring: nil,
            listener: listener,
            now: .now,
            tz: "UTC",
            detailIDs: []
        )

        do {
            _ = try await core.startDirect(
                viewerDID: did,
                handleOrDID: "",
                now: .now,
                tz: "UTC",
                detailIDs: []
            )
            Issue.record("StartDirect accepted an empty handle")
        } catch {
            #expect(error.localizedDescription.contains("StartDirect needs a handle or DID"))
        }
        do {
            _ = try await core.accept(
                viewerDID: did,
                conversationID: "",
                now: .now,
                tz: "UTC",
                detailIDs: []
            )
            Issue.record("Accept accepted an empty conversation URI")
        } catch {
            #expect(error.localizedDescription.contains("Accept needs a conversation space URI"))
        }
        do {
            _ = try await core.accept(
                viewerDID: did,
                conversationID: "not-a-conversation-link",
                now: .now,
                tz: "UTC",
                detailIDs: []
            )
            Issue.record("Accept accepted an invalid conversation URI")
        } catch {
            #expect(error.localizedDescription.contains("invalid conversation space URI"))
        }
        await core.close()
    }
}

// MARK: - Fakes

private enum FakeInviteError: Error, LocalizedError, Equatable, Sendable {
    case message(String)
    case reauth

    var errorDescription: String? {
        switch self {
        case let .message(message):
            message
        case .reauth:
            "oauth: reauth required"
        }
    }
}

private enum InviteStub: Sendable {
    case success(ConversationInvitationResult)
    case failure(FakeInviteError)

    func get() throws -> ConversationInvitationResult {
        switch self {
        case let .success(result):
            return result
        case let .failure(error):
            throw error
        }
    }
}

private struct InviteStartCall: Equatable, Sendable {
    let viewerDID: String
    let handleOrDID: String
}

private struct InviteAcceptCall: Equatable, Sendable {
    let viewerDID: String
    let conversationID: String
}

private actor FakeConversationInvitationBackend: ConversationInvitationBackend {
    private var startQueue: [InviteStub] = []
    private var acceptQueue: [InviteStub] = []
    private var starts: [InviteStartCall] = []
    private var accepts: [InviteAcceptCall] = []

    private var blockNextStart = false
    private var startIsBlocked = false
    private var startWaiters: [CheckedContinuation<Void, Never>] = []
    private var startRelease: CheckedContinuation<Void, Never>?

    func expectStart(_ stub: InviteStub) {
        startQueue.append(stub)
    }

    func expectAccept(_ stub: InviteStub) {
        acceptQueue.append(stub)
    }

    func startCalls() -> [InviteStartCall] { starts }
    func acceptCalls() -> [InviteAcceptCall] { accepts }

    func armStartBlock() {
        blockNextStart = true
    }

    func waitForStartBlocked() async {
        if startIsBlocked { return }
        await withCheckedContinuation { continuation in
            startWaiters.append(continuation)
        }
    }

    func releaseStartBlock() {
        startRelease?.resume()
        startRelease = nil
    }

    func startDirect(
        viewerDID: String,
        handleOrDID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        starts.append(InviteStartCall(viewerDID: viewerDID, handleOrDID: handleOrDID))
        if blockNextStart {
            blockNextStart = false
            startIsBlocked = true
            let waiters = startWaiters
            startWaiters.removeAll()
            for waiter in waiters {
                waiter.resume()
            }
            await withCheckedContinuation { continuation in
                startRelease = continuation
            }
            startIsBlocked = false
        }
        guard !startQueue.isEmpty else {
            throw FakeInviteError.message("no queued start result")
        }
        return try startQueue.removeFirst().get()
    }

    func accept(
        viewerDID: String,
        conversationID: String,
        now: Date,
        tz: String,
        detailIDs: [String]
    ) async throws -> ConversationInvitationResult {
        accepts.append(InviteAcceptCall(viewerDID: viewerDID, conversationID: conversationID))
        guard !acceptQueue.isEmpty else {
            throw FakeInviteError.message("no queued accept result")
        }
        return try acceptQueue.removeFirst().get()
    }
}

private actor InviteTestKeyBackend: AccountKeyBackend {
    func lookupKeyBackup() async throws -> RemoteKeyBackupLookup { .missing }
    func publishDeclaration() async throws {}
    func publishKeyBackup(_ backupJSON: Data) async throws {}
    func publishMemberKey(conversationID: String) async throws {}
}

private actor InviteTestReminderCenter: ReminderNotificationCenter {
    func authorizationStatus() async -> UNAuthorizationStatus { .denied }
    func requestAuthorization() async -> Bool { false }
    func pendingIdentifiers() async -> [String] { [] }
    func removePending(identifiers: [String]) async {}
    func addCalendarReminder(
        identifier: String,
        title: String,
        body: String,
        dateMatching: DateComponents
    ) async throws {}
}

private actor ReauthLog {
    private var messages: [String: [String]] = [:]

    func record(_ did: String, message: String) {
        messages[did, default: []].append(message)
    }

    func messages(for did: String) -> [String] {
        messages[did] ?? []
    }
}
