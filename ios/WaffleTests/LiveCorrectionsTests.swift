import Foundation
import Synchronization
import Testing
import UserNotifications
import WaffleCore
@testable import Waffle

@Suite(.serialized)
struct LiveCorrectionsTests {
    private func tempRoot() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-corrections-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func mobileSession(
        did: String,
        accessToken: String = "access-token",
        refreshToken: String = "refresh-token",
        expiresAt: Date = Date().addingTimeInterval(3600)
    ) -> MobileSession {
        let raw = MobileSession()
        raw.did = did
        raw.pdsurl = "https://pds.invalid"
        raw.issuer = "https://pds.invalid"
        raw.clientID = OAuthConfig.clientID
        raw.scope = "atproto transition:generic"
        raw.accessToken = accessToken
        raw.refreshToken = refreshToken
        raw.expiresAtUnix = Int64(expiresAt.timeIntervalSince1970)
        raw.dPoPNonce = "nonce-1"
        return raw
    }

    private func storedSession(
        did: String,
        keyID: String,
        accessToken: String = "access-token",
        refreshToken: String = "refresh-token",
        expiresAt: Date = Date().addingTimeInterval(3600)
    ) -> StoredSession {
        StoredSession(
            session: mobileSession(
                did: did,
                accessToken: accessToken,
                refreshToken: refreshToken,
                expiresAt: expiresAt
            ),
            dpopKeyID: keyID
        )
    }

    private final class SessionCallbackBox: @unchecked Sendable {
        private let lock = NSLock()
        private var value: StoredSession?

        func set(_ updated: StoredSession) {
            lock.lock()
            value = updated
            lock.unlock()
        }

        func current() -> StoredSession? {
            lock.lock()
            defer { lock.unlock() }
            return value
        }
    }

    private final class CoordinatorFixture {
        let coordinator: MobileSessionCoordinator
        let signer: KeychainSigner
        let bridge: CoreListenerBridge
        let rotated: SessionCallbackBox

        init(did: String, sessionFactory: (String) -> MobileSession) throws {
            let signer = try KeychainSigner.create(kind: .software)
            let rotated = SessionCallbackBox()
            let bridge = CoreListenerBridge(
                dpopKeyID: signer.keyID,
                onSessionChanged: { value in rotated.set(value) },
                onDataChanged: { _ in }
            )
            var error: NSError?
            guard let coordinator = MobileNewSessionCoordinator(
                sessionFactory(did),
                signer,
                bridge,
                &error
            ) else {
                try? KeychainSigner.delete(keyID: signer.keyID)
                throw error ?? CoreError.unavailable("session coordinator")
            }
            self.signer = signer
            self.bridge = bridge
            self.coordinator = coordinator
            self.rotated = rotated
        }
    }

    private func makeCoordinator(did: String) throws -> CoordinatorFixture {
        try CoordinatorFixture(did: did) { mobileSession(did: $0) }
    }

    // MARK: - Cross-language exported coordinator & CAS

    @Test func exportedCoordinatorSharesSessionAndCASIsSafe() throws {
        let root = try tempRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let did = "did:plc:coord-\(UUID().uuidString)"
        let made = try makeCoordinator(did: did)
        defer {
            made.coordinator.close()
            try? KeychainSigner.delete(keyID: made.signer.keyID)
        }

        #expect(made.coordinator.session()?.did == did)
        #expect(made.coordinator.generation() == 1)

        var error: NSError?
        let client = try #require(
            MobileNewWaffleClientWithCoordinator(
                made.coordinator,
                root.path(percentEncoded: false),
                made.bridge,
                &error
            )
        )
        error = nil
        let manager = try #require(
            MobileNewUploadManagerWithCoordinator(
                made.coordinator,
                root.path(percentEncoded: false),
                made.bridge,
                &error
            )
        )
        try client.setGroupHost("")
        try manager.setGroupHost("")
        #expect(throws: (any Error).self) {
            try client.setGroupHost("http://insecure.example.com")
        }
        #expect(throws: (any Error).self) {
            try manager.setGroupHost("http://insecure.example.com")
        }
        try client.setGroupHost("https://groups.example.com")
        try manager.setGroupHost("https://groups.example.com")
        client.close()

        let next = mobileSession(
            did: did,
            accessToken: "access-2",
            refreshToken: "refresh-2"
        )
        var adopted = ObjCBool(false)
        try made.coordinator.updateSession("refresh-token", next: next, ret0_: &adopted)
        #expect(adopted.boolValue)
        #expect(made.coordinator.session()?.accessToken == "access-2")
        #expect(made.coordinator.generation() == 2)
        #expect(made.rotated.current()?.refreshToken == "refresh-2")

        let stale = mobileSession(did: did, accessToken: "access-3", refreshToken: "refresh-3")
        var staleAdopted = ObjCBool(false)
        try made.coordinator.updateSession("refresh-token", next: stale, ret0_: &staleAdopted)
        #expect(!staleAdopted.boolValue)
        #expect(made.coordinator.session()?.refreshToken == "refresh-2")
        #expect(made.coordinator.generation() == 2)

        let wrongAccount = mobileSession(
            did: "did:plc:other-\(UUID().uuidString)",
            accessToken: "access-x",
            refreshToken: "refresh-x"
        )
        #expect(throws: (any Error).self) {
            var out = ObjCBool(false)
            try made.coordinator.updateSession("refresh-2", next: wrongAccount, ret0_: &out)
        }
        #expect(made.coordinator.session()?.accessToken == "access-2")
        manager.close()
    }

    // MARK: - Cross-language exported step-aware completion / retry

    @Test func exportedCompleteUploadStepEnforcesStepIndexAndRetry() throws {
        let root = try tempRoot()
        defer { try? FileManager.default.removeItem(at: root) }
        let did = "did:plc:upload-\(UUID().uuidString)"
        let made = try makeCoordinator(did: did)
        defer {
            made.coordinator.close()
            try? KeychainSigner.delete(keyID: made.signer.keyID)
        }

        let uploadsDir = root.appending(path: "uploads", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: uploadsDir, withIntermediateDirectories: true)
        var cidError: NSError?
        let cid = try #require(MobileCIDForRaw(Data("blob-content".utf8), &cidError))
        let expectedRef: [String: Any] = [
            "$type": "blob",
            "ref": ["$link": cid],
            "mimeType": "application/octet-stream",
            "size": 12,
        ]
        let job: [String: Any] = [
            "id": "job1",
            "conversationId": "at://did:plc:owner/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
            "authorDid": did,
            "state": "pending",
            "createdAtMs": 1_700_000_000_000,
            "steps": [
                [
                    "index": 0,
                    "kind": "blob",
                    "cid": cid,
                    "mimeType": "application/octet-stream",
                    "expectedRef": expectedRef,
                ],
                [
                    "index": 1,
                    "kind": "record",
                    "space": "at://did:plc:owner/space/app.sippy.temp.conversation/3k7x2ab3cd4ef",
                    "rkey": "3k7x2ab3cd4ef",
                    "collection": "app.sippy.temp.video",
                    "record": [String: Any](),
                ],
            ],
        ]
        let queueData = try JSONSerialization.data(withJSONObject: ["version": 1, "jobs": [job]])
        try queueData.write(to: uploadsDir.appending(path: "queue.json"))

        var error: NSError?
        let manager = try #require(
            MobileNewUploadManagerWithCoordinator(
                made.coordinator,
                root.path(percentEncoded: false),
                made.bridge,
                &error
            )
        )
        defer { manager.close() }

        func pendingJob() -> MobileUploadJob? {
            guard let list = manager.pendingUploads(), list.len() > 0 else { return nil }
            return list.get(0)
        }
        func complete(step: Int, status: Int, body: Data, nonce: String = "") throws -> Bool {
            var done = ObjCBool(false)
            try manager.completeUploadStep(
                "job1",
                step: step,
                status: status,
                body: body,
                dpopNonce: nonce,
                ret0_: &done
            )
            return done.boolValue
        }

        #expect(pendingJob()?.completedSteps == 0)
        let recordReceipt = try JSONSerialization.data(
            withJSONObject: ["uri": "at://did:plc:owner/space/app.sippy.temp.conversation/3k7x2ab3cd4ef/did:plc:owner/app.sippy.temp.video/job1", "cid": "bafyreirecord"]
        )
        let blobReceipt = try JSONSerialization.data(withJSONObject: ["blob": expectedRef])

        // Out-of-order record completion is rejected without advancing.
        #expect(throws: (any Error).self) {
            _ = try complete(step: 1, status: 200, body: recordReceipt)
        }
        #expect(pendingJob()?.completedSteps == 0)

        // Completing step 0 with its blob receipt advances only step 0.
        #expect(try complete(step: 0, status: 200, body: blobReceipt, nonce: "nonce-2") == false)
        #expect(pendingJob()?.completedSteps == 1)

        // Duplicate completion for the already-finished step is idempotent.
        #expect(try complete(step: 0, status: 200, body: blobReceipt) == false)
        #expect(pendingJob()?.completedSteps == 1)

        // A blob receipt on the record step fails permanently, never publishes.
        #expect(throws: (any Error).self) {
            _ = try complete(step: 1, status: 200, body: blobReceipt)
        }
        #expect(pendingJob()?.state == "failed")

        // Explicit RetryUpload restores the persisted failed job.
        try manager.retryUpload("job1")
        #expect(pendingJob()?.state == "publishing")
        #expect(pendingJob()?.completedSteps == 1)

        // Only a real record receipt finishes the job.
        #expect(try complete(step: 1, status: 200, body: recordReceipt) == true)
        #expect(manager.pendingUploads()?.len() == 0)
    }

    // MARK: - Key material manager: restore before create & publication retries

    @Test func keyMaterialRestoresRemoteBackupBeforeCreatingNewIdentity() async throws {
        let did = "did:plc:keyrestore-\(UUID().uuidString)"
        defer { try? KeyringStore.delete(forDID: did) }
        let original = try KeyringStore.createAndSave(forDID: did)
        let passphraseBackup = try KeyringStore.sealPassphraseBackup(
            forDID: did,
            passphrase: "correct horse battery staple"
        )
        let originalKeyID = original.activeKeyID()
        try KeyringStore.delete(forDID: did)

        let backend = FakeAccountKeyBackend(backup: .found(passphraseBackup))
        let manager = KeyMaterialManager(did: did, backend: backend)

        let outcome = await manager.bootstrap()
        guard case .restoreRequired = outcome else {
            Issue.record("expected restoreRequired, got \(outcome)")
            return
        }
        // No local keyring was silently created while a remote backup exists.
        #expect(try KeyringStore.load(forDID: did) == nil)

        await #expect(throws: (any Error).self) {
            _ = try await manager.restoreRemote(passphrase: "wrong passphrase")
        }
        #expect(try KeyringStore.load(forDID: did) == nil)

        let restored = try await manager.restoreRemote(passphrase: "correct horse battery staple")
        #expect(restored.raw.activeKeyID() == originalKeyID)
        #expect(try KeyringStore.load(forDID: did)?.activeKeyID() == originalKeyID)

        let publishError = await manager.publishPending(conversationIDs: ["conv-a"])
        #expect(publishError == nil)
        #expect(await backend.declarationCount() == 1)
        #expect(await backend.publishedBackups().isEmpty)
        #expect(await backend.publishedMembers() == ["conv-a"])
    }

    @Test func keyMaterialCreatesOnlyWhenRemoteMissingAndRetriesFailedPublication() async throws {
        let did = "did:plc:keycreate-\(UUID().uuidString)"
        defer { try? KeyringStore.delete(forDID: did) }
        let backend = FakeAccountKeyBackend(backup: .missing)
        await backend.failNextDeclaration()
        let manager = KeyMaterialManager(did: did, backend: backend)

        let outcome = await manager.bootstrap()
        #expect(outcome == .ready)
        let created = try #require(try KeyringStore.load(forDID: did))

        // Declaration fails once, backup still publishes; member keys publish.
        let firstError = await manager.publishPending(conversationIDs: ["conv-1", "conv-2"])
        #expect(firstError != nil)
        #expect(await backend.declarationCount() == 1)
        let backups = await backend.publishedBackups()
        #expect(backups.count == 1)
        #expect(backups.first == (try KeyringStore.sealedBackupJSON(forDID: did)))
        #expect(await backend.publishedMembers() == ["conv-1", "conv-2"])

        // Retry only the still-pending declaration; backup/members are not repeated.
        let secondError = await manager.publishPending(conversationIDs: ["conv-1", "conv-2"])
        #expect(secondError == nil)
        #expect(await backend.declarationCount() == 2)
        #expect(await backend.publishedBackups().count == 1)
        #expect(await backend.publishedMembers() == ["conv-1", "conv-2"])
    }

    @Test func concurrentBootstrapSerializesAndKeepsOneKeyIdentity() async throws {
        let did = "did:plc:keyboot-\(UUID().uuidString)"
        defer { try? KeyringStore.delete(forDID: did) }
        let backend = FakeAccountKeyBackend(backup: .missing)
        let manager = KeyMaterialManager(did: did, backend: backend)

        await backend.armLookupBlock()
        let first = Task { await manager.bootstrap() }
        await backend.waitForLookupBlocked()
        let second = Task { await manager.bootstrap() }
        try? await Task.sleep(for: .milliseconds(20))
        await backend.releaseLookupBlock()
        let firstOutcome = await first.value
        let secondOutcome = await second.value
        #expect(firstOutcome == .ready)
        #expect(secondOutcome == .ready)
        // The second bootstrap waited and reused the installed keyring rather
        // than issuing another lookup/creation.
        #expect(await backend.lookupCount() == 1)
        let currentHandle = await manager.currentKeyring()
        let handle = try #require(currentHandle)
        let activeKeyID = handle.raw.activeKeyID()
        #expect(try KeyringStore.load(forDID: did)?.activeKeyID() == activeKeyID)
    }

    @Test func keyMaterialNeverReplacesCorruptLocalOrUnknownRemoteState() async throws {
        let corruptDID = "did:plc:keycorrupt-\(UUID().uuidString)"
        let unknownDID = "did:plc:keyunknown-\(UUID().uuidString)"
        defer {
            try? KeyringStore.delete(forDID: corruptDID)
            try? KeyringStore.delete(forDID: unknownDID)
        }
        let corruptBytes = Data("not-json".utf8)
        try Keychain.set(corruptBytes, service: KeyringStore.bundleService, account: corruptDID)
        let corruptBackend = FakeAccountKeyBackend(backup: .missing)
        let corruptManager = KeyMaterialManager(did: corruptDID, backend: corruptBackend)
        let corruptOutcome = await corruptManager.bootstrap()
        guard case .restoreRequired = corruptOutcome else {
            Issue.record("corrupt local keyring must require restore, got \(corruptOutcome)")
            return
        }
        #expect(try Keychain.data(service: KeyringStore.bundleService, account: corruptDID) == corruptBytes)

        let unknownBackend = FakeAccountKeyBackend(backup: .missing)
        await unknownBackend.failNextLookup()
        let unknownManager = KeyMaterialManager(did: unknownDID, backend: unknownBackend)
        let unknownOutcome = await unknownManager.bootstrap()
        guard case .failed = unknownOutcome else {
            Issue.record("lookup failure must fail closed, got \(unknownOutcome)")
            return
        }
        #expect(try KeyringStore.load(forDID: unknownDID) == nil)
    }

    @Test func keyMaterialPreservesPublishedPassphraseBackupAcrossRelaunch() async throws {
        let did = "did:plc:keybackup-\(UUID().uuidString)"
        defer { try? KeyringStore.delete(forDID: did) }
        _ = try KeyringStore.createAndSave(forDID: did)
        let passphraseBackup = try KeyringStore.sealPassphraseBackup(
            forDID: did,
            passphrase: "another passphrase"
        )
        let backend = FakeAccountKeyBackend(backup: .found(passphraseBackup))
        let manager = KeyMaterialManager(did: did, backend: backend)
        #expect(await manager.bootstrap() == .ready)
        let error = await manager.publishPending(conversationIDs: [])
        #expect(error == nil)
        // Existing remote (passphrase-sealed) backup is never overwritten by
        // the local recovery-sealed bundle on a later launch.
        #expect(await backend.publishedBackups().isEmpty)
        #expect(await backend.declarationCount() == 1)
    }

    // MARK: - Reminder scheduler superseded-schedule cleanup

    @Test func reminderSchedulerSupersededScheduleNeverRemovesNewerSchedule() async throws {
        let center = SuspendingReminderCenter()
        let scheduler = ReminderScheduler(center: center)
        let tz = try #require(TimeZone(identifier: "UTC"))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = tz
        let midnight = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 1, day: 4, hour: 0, minute: 0))
        )
        let now = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 1, day: 3, hour: 12, minute: 0))
        )

        await center.armBlockNextAdd()
        let first = Task {
            await scheduler.schedule(
                dueDayMidnights: [midnight, midnight.addingTimeInterval(7 * 86_400)],
                minutesFromMidnight: 9 * 60,
                timeZone: tz,
                now: now
            )
        }
        let blockedIdentifier = await center.waitForBlockedAdd()

        // A newer schedule runs while the first is suspended inside add.
        let nextMidnight = midnight.addingTimeInterval(86_400)
        await scheduler.schedule(
            dueDayMidnights: [nextMidnight],
            minutesFromMidnight: 10 * 60,
            timeZone: tz,
            now: now
        )
        await center.releaseBlockedAdd()
        await first.value

        let pending = await center.pendingIdentifiers()
        #expect(pending.count == 1)
        #expect(!pending.contains(blockedIdentifier))
        #expect(ReminderScheduler.scheduleToken(of: blockedIdentifier) != nil)
    }

    @Test func reminderSchedulerClearPendingCancelsInFlightScheduleOwnReminders() async throws {
        let center = SuspendingReminderCenter()
        let scheduler = ReminderScheduler(center: center)
        let tz = try #require(TimeZone(identifier: "UTC"))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = tz
        let midnight = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 2, day: 1, hour: 0, minute: 0))
        )
        let now = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 1, day: 31, hour: 12, minute: 0))
        )

        await center.armBlockNextAdd()
        let first = Task {
            await scheduler.schedule(
                dueDayMidnights: [midnight],
                minutesFromMidnight: 9 * 60,
                timeZone: tz,
                now: now
            )
        }
        _ = await center.waitForBlockedAdd()
        await scheduler.clearPending()
        await center.releaseBlockedAdd()
        await first.value
        #expect(await center.pendingIdentifiers().isEmpty)
    }

    // MARK: - Background URLSession orphan completion resolution

    @Test func backgroundRegistryResolvesOrphanWhenAuthResolvedSignedOut() async throws {
        let registry = BackgroundUploadRegistry()
        let id = "app.waffle.tests.orphan.\(UUID().uuidString)"
        let calls = Mutex(0)
        registry.handleBackgroundEvents(identifier: id) {
            calls.withLock { $0 += 1 }
        }
        #expect(registry.hasPendingEntry(for: id))
        registry.resolveActiveAccount(nil)
        try? await Task.sleep(for: .milliseconds(40))
        #expect(calls.withLock { $0 } == 1)
        #expect(!registry.hasPendingEntry(for: id))

        // A late event after auth resolved signed-out completes immediately
        // without waiting for any coordinator to attach.
        let lateID = "app.waffle.tests.late.\(UUID().uuidString)"
        let lateCalls = Mutex(0)
        registry.handleBackgroundEvents(identifier: lateID) {
            lateCalls.withLock { $0 += 1 }
        }
        try? await Task.sleep(for: .milliseconds(40))
        #expect(lateCalls.withLock { $0 } == 1)
        #expect(!registry.hasPendingEntry(for: lateID))
    }

    @Test func backgroundRegistryResolvesOtherAccountButKeepsExpectedForAttach() async throws {
        let registry = BackgroundUploadRegistry()
        let didA = "did:plc:bg-a-\(UUID().uuidString)"
        let didB = "did:plc:bg-b-\(UUID().uuidString)"
        let idA = BackgroundUploadRegistry.sessionIdentifier(forDID: didA)
        let idB = BackgroundUploadRegistry.sessionIdentifier(forDID: didB)
        let callsA = Mutex(0)
        let callsB = Mutex(0)
        registry.handleBackgroundEvents(identifier: idA) { callsA.withLock { $0 += 1 } }
        registry.handleBackgroundEvents(identifier: idB) { callsB.withLock { $0 += 1 } }

        registry.resolveActiveAccount(didA)
        try? await Task.sleep(for: .milliseconds(40))
        #expect(callsB.withLock { $0 } == 1)
        #expect(callsA.withLock { $0 } == 0)
        #expect(registry.hasPendingEntry(for: idA))
        #expect(!registry.hasPendingEntry(for: idB))

        let attached = registry.attach(
            identifier: idA,
            customConfiguration: .ephemeral,
            consumer: { _ in }
        )
        #expect(attached.sessionToken == registry.activeSessionToken(for: idA))
        registry.detachAndInvalidate(identifier: idA)
    }

    @Test func backgroundRegistryKeepsActiveAccountEventForPostAuthAttach() async throws {
        let registry = BackgroundUploadRegistry()
        let did = "did:plc:bg-active-\(UUID().uuidString)"
        let id = BackgroundUploadRegistry.sessionIdentifier(forDID: did)
        let calls = Mutex(0)
        registry.resolveActiveAccount(did)
        registry.handleBackgroundEvents(identifier: id) {
            calls.withLock { $0 += 1 }
        }
        #expect(registry.hasPendingEntry(for: id))
        #expect(calls.withLock { $0 } == 0)

        let attached = registry.attach(
            identifier: id,
            customConfiguration: .ephemeral,
            consumer: { _ in }
        )
        registry.finishBackgroundEvents(for: id, sessionToken: attached.sessionToken)
        try? await Task.sleep(for: .milliseconds(40))
        #expect(calls.withLock { $0 } == 1)
        registry.detachAndInvalidate(identifier: id)
        #expect(!registry.hasPendingEntry(for: id))
    }

    @Test func reminderSchedulerCleansPreviousProcessIdentifiersRegardlessOfToken() async throws {
        let center = SuspendingReminderCenter()
        let tz = try #require(TimeZone(identifier: "UTC"))
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = tz
        let midnight = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 3, day: 7, hour: 0, minute: 0))
        )
        let now = try #require(
            calendar.date(from: DateComponents(year: 2027, month: 3, day: 6, hour: 12, minute: 0))
        )

        // Identifiers from a prior process carry arbitrary old tokens.
        await center.seedPending([
            "app.waffle.reminder.2.0",
            "app.waffle.reminder.7.1",
            "app.waffle.reminder.0",
        ])
        let freshClear = ReminderScheduler(center: center)
        await freshClear.clearPending()
        #expect(await center.pendingIdentifiers().isEmpty)

        await center.seedPending([
            "app.waffle.reminder.2.0",
            "app.waffle.reminder.7.1",
        ])
        let freshSchedule = ReminderScheduler(center: center)
        await freshSchedule.schedule(
            dueDayMidnights: [midnight],
            minutesFromMidnight: 9 * 60,
            timeZone: tz,
            now: now
        )
        let pending = await center.pendingIdentifiers()
        #expect(pending.count == 1)
        #expect(!pending.contains("app.waffle.reminder.2.0"))
        #expect(!pending.contains("app.waffle.reminder.7.1"))
    }

    @Test func keyMaterialAdoptDuringPublicationRepublishesForNewKeyring() async throws {
        let did = "did:plc:keyrace-\(UUID().uuidString)"
        defer { try? KeyringStore.delete(forDID: did) }
        _ = try KeyringStore.createAndSave(forDID: did)
        let backend = FakeAccountKeyBackend(backup: .found(Data("remote".utf8)))
        let manager = KeyMaterialManager(did: did, backend: backend)
        #expect(await manager.bootstrap() == .ready)

        await backend.armDeclarationBlock()
        let first = Task { await manager.publishPending(conversationIDs: ["conv-1"]) }
        await backend.waitForDeclarationBlocked()

        var generationError: NSError?
        let restoredRaw = try #require(MobileGenerateKeyring(&generationError))
        await manager.adoptRestored(KeyringHandle(raw: restoredRaw))
        await backend.releaseDeclarationBlock()
        let firstError = await first.value
        #expect(firstError == nil)
        // The old pass must not have hidden the new keyring's publication.
        let second = await manager.publishPending(conversationIDs: ["conv-1"])
        #expect(second == nil)
        #expect(await backend.declarationCount() == 2)
        #expect(await backend.publishedMembers() == ["conv-1"])
    }

    @Test @MainActor func restoreKeyringCancelsWhenAccountSwitchesDuringLookup() async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.keyrace.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        let didA = "did:plc:keyra-\(UUID().uuidString)"
        let didB = "did:plc:keyrb-\(UUID().uuidString)"
        let signerA = try KeychainSigner.create(kind: .software)
        let signerB = try KeychainSigner.create(kind: .software)
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
            try? KeychainSigner.delete(keyID: signerA.keyID)
            try? KeychainSigner.delete(keyID: signerB.keyID)
            try? KeyringStore.delete(forDID: didA)
            try? KeyringStore.delete(forDID: didB)
        }
        _ = try KeyringStore.createAndSave(forDID: didB)
        let originalA = try KeyringStore.createAndSave(forDID: didA)
        let backup = try KeyringStore.sealPassphraseBackup(forDID: didA, passphrase: "pw")
        let originalAKeyID = originalA.activeKeyID()
        try KeyringStore.delete(forDID: didA)

        let backendA = FakeAccountKeyBackend(backup: .found(backup))
        let backendB = FakeAccountKeyBackend(backup: .missing)
        let prefs = Preferences(defaults: defaults)
        let scheduler = ReminderScheduler(center: SuspendingReminderCenter())
        let store = WaffleStore(
            preferences: prefs,
            rootCacheDir: root,
            reminderScheduler: scheduler,
            groupHost: nil,
            keyBackendFactory: { did, _ in
                did == didA ? backendA : backendB
            }
        )

        await store.startLive(
            session: storedSession(did: didA, keyID: signerA.keyID),
            sessionGeneration: 1,
            onSessionRotated: { _, _ in },
            onReauthRequired: { _ in }
        )
        #expect(store.keyringNeedsRestore)

        await backendA.armLookupBlock()
        let restore = Task { @MainActor in
            await store.restoreKeyringFromRemote(passphrase: "pw")
        }
        await backendA.waitForLookupBlocked()
        await store.startLive(
            session: storedSession(did: didB, keyID: signerB.keyID),
            sessionGeneration: 2,
            onSessionRotated: { _, _ in },
            onReauthRequired: { _ in }
        )
        await backendA.releaseLookupBlock()
        let outcome = await restore.value
        #expect(outcome == .cancelled)
        #expect(store.activeAccountDID == didB)
        #expect(!store.keyringNeedsRestore)
        #expect(await backendA.declarationCount() == 0)
        #expect(await backendA.publishedBackups().isEmpty)
        #expect(await backendA.publishedMembers().isEmpty)
        // The backup itself decrypts to the original key identity.
        #expect(try KeyringStore.load(forDID: didA)?.activeKeyID() == originalAKeyID)
        await store.stop()
    }

    // MARK: - Profile avatar semantics

    @Test func profileAvatarPolicyNeverUploadsStaleUnchangedCache() throws {
        let stale = Data("old-photo".utf8)
        let unchanged = ProfileAvatarPolicy.savePlan(
            selection: .unchanged,
            photoData: stale,
            avatarMime: "image/jpeg"
        )
        #expect(unchanged == ProfileAvatarSavePlan(avatarBytes: nil, avatarMime: "", removeAvatar: false))

        let removed = ProfileAvatarPolicy.savePlan(
            selection: .removed,
            photoData: stale,
            avatarMime: "image/jpeg"
        )
        #expect(removed == ProfileAvatarSavePlan(avatarBytes: nil, avatarMime: "", removeAvatar: true))

        let replaced = ProfileAvatarPolicy.savePlan(
            selection: .replaced,
            photoData: stale,
            avatarMime: "image/png"
        )
        #expect(replaced?.avatarBytes == stale)
        #expect(replaced?.avatarMime == "image/png")
        #expect(replaced?.removeAvatar == false)
        #expect(ProfileAvatarPolicy.savePlan(selection: .replaced, photoData: nil, avatarMime: "image/jpeg") == nil)

        let remoteCID = "bafkrei-remote"
        #expect(
            ProfileAvatarPolicy.hydrationDecision(
                remoteCID: remoteCID,
                cachedCID: "bafkrei-old",
                cachedData: stale,
                computedCID: { _ in "bafkrei-old" }
            ) == .download
        )
        #expect(
            ProfileAvatarPolicy.hydrationDecision(
                remoteCID: remoteCID,
                cachedCID: remoteCID,
                cachedData: stale,
                computedCID: { _ in remoteCID }
            ) == .keep
        )
        #expect(
            ProfileAvatarPolicy.hydrationDecision(
                remoteCID: remoteCID,
                cachedCID: "",
                cachedData: stale,
                computedCID: { _ in remoteCID }
            ) == .keep
        )
        #expect(
            ProfileAvatarPolicy.hydrationDecision(
                remoteCID: "",
                cachedCID: remoteCID,
                cachedData: stale,
                computedCID: { _ in remoteCID }
            ) == .clear
        )
    }

    @Test @MainActor func rotatedSessionPersistsSynchronouslyAndRejectsOutOfOrderOverwrite() async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.rotpersist.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        let did = "did:plc:rotpersist-\(UUID().uuidString)"
        let signer = try KeychainSigner.create(kind: .software)
        try? SessionStore.delete()
        defer {
            try? SessionStore.delete()
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
            try? KeychainSigner.delete(keyID: signer.keyID)
            try? KeyringStore.delete(forDID: did)
        }
        _ = try KeyringStore.createAndSave(forDID: did)
        let prefs = Preferences(defaults: defaults)
        let store = WaffleStore(
            preferences: prefs,
            rootCacheDir: root,
            reminderScheduler: ReminderScheduler(center: SuspendingReminderCenter()),
            groupHost: nil
        )
        let authority = SessionAuthority()
        let initial = storedSession(did: did, keyID: signer.keyID)
        let generation = try authority.activateNewSignIn(initial)
        let persistCalls = Mutex(0)
        let r2Entered = TestSignal()
        let r2Release = TestSignal()

        await store.startLive(
            session: initial,
            sessionGeneration: generation,
            persistRotation: { rotated, expectedGeneration, isCurrent in
                persistCalls.withLock { $0 += 1 }
                if rotated.refreshToken == "refresh-r2" {
                    r2Entered.signal()
                    r2Release.wait()
                }
                return try authority.persistRotation(
                    rotated,
                    expectedGeneration: expectedGeneration,
                    isCurrent: isCurrent
                )
            },
            onSessionRotated: { _, _ in },
            onReauthRequired: { _ in }
        )
        guard let coordinator = store.activeSessionCoordinator() else {
            await store.stop()
            Issue.record("no active coordinator")
            return
        }
        let current = try #require(coordinator.currentSession())
        var r2 = current
        r2.accessToken = "access-r2"
        r2.refreshToken = "refresh-r2"
        var r3 = r2
        r3.accessToken = "access-r3"
        r3.refreshToken = "refresh-r3"

        let firstUpdate = Task.detached {
            try coordinator.updateSessionCAS(
                expectedRefreshToken: current.refreshToken,
                next: r2
            )
        }
        r2Entered.wait()
        // r3 finishes while r2's listener callback is still blocked.
        let secondUpdate = Task.detached {
            try coordinator.updateSessionCAS(
                expectedRefreshToken: r2.refreshToken,
                next: r3
            )
        }
        let adopted3 = try await secondUpdate.value
        #expect(adopted3)
        // Persistence happened synchronously inside r3's listener before the Go
        // updateSession call returned, while the r2 callback was still pending.
        #expect(try SessionStore.load()?.refreshToken == "refresh-r3")

        r2Release.signal()
        let adopted2 = try await firstUpdate.value
        #expect(adopted2)
        // The delayed r2 callback is stale versus the coordinator's current r3
        // session and must not overwrite the newer single-use refresh token.
        #expect(try SessionStore.load()?.refreshToken == "refresh-r3")
        #expect(persistCalls.withLock { $0 } == 2)
        await store.stop()
    }

    // MARK: - Media segment timeline & fixture bytes

    @Test func segmentTimelineRejectsEarlyKeyframeBoundaryAndNonSyncStart() throws {
        let valid: [SegmentTimelineSample] = [
            SegmentTimelineSample(index: 0, startSeconds: 0, durationSeconds: 6, firstVideoSampleIsSync: true),
            SegmentTimelineSample(index: 1, startSeconds: 6, durationSeconds: 6, firstVideoSampleIsSync: true),
            SegmentTimelineSample(index: 2, startSeconds: 12, durationSeconds: 5, firstVideoSampleIsSync: true),
        ]
        try SegmentTimelineValidator.validate(valid)

        let early: [SegmentTimelineSample] = [
            SegmentTimelineSample(index: 0, startSeconds: 0, durationSeconds: 5.9, firstVideoSampleIsSync: true),
            SegmentTimelineSample(index: 1, startSeconds: 5.9, durationSeconds: 6, firstVideoSampleIsSync: true),
        ]
        #expect(throws: MediaSegmenter.SegmenterError.segmentBoundaryTooShort(index: 1, actualMs: 5900, minimumMs: 6000)) {
            try SegmentTimelineValidator.validate(early)
        }

        let nonSync: [SegmentTimelineSample] = [
            SegmentTimelineSample(index: 0, startSeconds: 0, durationSeconds: 6, firstVideoSampleIsSync: false),
        ]
        #expect(throws: MediaSegmenter.SegmenterError.nonSyncSegmentStart(index: 0)) {
            try SegmentTimelineValidator.validate(nonSync)
        }

        // A short clip has one sync sample and no >=6s boundary requirement;
        // a malformed/empty timeline is rejected.
        try SegmentTimelineValidator.validate([
            SegmentTimelineSample(index: 0, startSeconds: 0, durationSeconds: 2.5, firstVideoSampleIsSync: true),
        ])
        #expect(throws: MediaSegmenter.SegmenterError.emptyOutput) {
            try SegmentTimelineValidator.validate([])
        }
        #expect(throws: MediaSegmenter.SegmenterError.invalidSegmentTimeline("segment indices are not sequential")) {
            try SegmentTimelineValidator.validate([
                SegmentTimelineSample(index: 1, startSeconds: 0, durationSeconds: 6, firstVideoSampleIsSync: true),
            ])
        }
        #expect(throws: MediaSegmenter.SegmenterError.invalidSegmentDuration(index: 0, milliseconds: 0)) {
            try SegmentTimelineValidator.validate([
                SegmentTimelineSample(index: 0, startSeconds: 0, durationSeconds: 0, firstVideoSampleIsSync: true),
            ])
        }
    }

    @Test func demoFixtureSegmentsStartOnSyncSamplesWithSixSecondBoundaries() throws {
        let root = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let fixture = root.appending(path: "fixtures/media/demo-encrypted", directoryHint: .isDirectory)
        let record = try Data(contentsOf: fixture.appending(path: "record.json"))
        let key = try #require(MobileDemoMediaKey())
        var error: NSError?
        let source = try #require(
            MobileOpenEncryptedMedia(
                record,
                fixture.appending(path: "blobs").path(percentEncoded: false),
                key,
                &error
            )
        )
        let initData = try source.codecInit()
        let initInfo = try #require(FMP4Inspector.inspectInitialization(initData))
        var samples: [SegmentTimelineSample] = []
        for index in 0..<Int(source.segmentCount()) {
            let data = try source.segment(index)
            let inspection = try #require(FMP4Inspector.inspectSegment(data, initialization: initInfo))
            #expect(inspection.firstVideoSampleIsSync)
            samples.append(
                SegmentTimelineSample(
                    index: index,
                    startSeconds: inspection.firstVideoSampleStartSeconds,
                    durationSeconds: Double(source.segmentDurationMs(index)) / 1000,
                    firstVideoSampleIsSync: inspection.firstVideoSampleIsSync
                )
            )
        }
        #expect(samples.count == 6)
        #expect(abs(samples[0].startSeconds) < 0.001)
        #expect(samples[1].startSeconds >= 6.0)
        try SegmentTimelineValidator.validate(samples)
    }

    @Test func runtimeSegmentationProducesSyncBoundariesAtOrAfterSixSeconds() async throws {
        let repoRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
        let input = repoRoot.appending(path: "fixtures/videos/demo/leo.mp4")
        let output = try tempRoot()
        defer { try? FileManager.default.removeItem(at: output) }

        let staged = try await MediaSegmenter.segment(inputURL: input, outputDirectory: output)
        #expect(staged.segmentCount >= 2)
        #expect(staged.durationsMs.count == staged.segmentCount)
        #expect(staged.durationsMs.allSatisfy { $0 >= 1 && $0 <= MediaSegmenter.maxSegmentDurationMs })

        let initData = try Data(contentsOf: output.appending(path: "init.mp4"))
        let initInfo = try #require(FMP4Inspector.inspectInitialization(initData))
        var samples: [SegmentTimelineSample] = []
        for index in 0..<staged.segmentCount {
            let segmentData = try Data(contentsOf: output.appending(path: "seg-\(index).m4s"))
            let inspection = try #require(FMP4Inspector.inspectSegment(segmentData, initialization: initInfo))
            #expect(inspection.firstVideoSampleIsSync)
            samples.append(
                SegmentTimelineSample(
                    index: index,
                    startSeconds: inspection.firstVideoSampleStartSeconds,
                    durationSeconds: Double(staged.durationsMs[index]) / 1000,
                    firstVideoSampleIsSync: inspection.firstVideoSampleIsSync
                )
            )
        }
        try SegmentTimelineValidator.validate(samples)
        #expect(samples.count >= 2)
        #expect(samples[1].startSeconds >= MediaSegmenter.segmentIntervalSeconds)
    }

    // MARK: - Stale remote playback reauth cannot sign out a new account

    @Test @MainActor func staleRemotePlaybackReauthErrorCannotSignOutNewAccount() async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.reauth.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        let didA = "did:plc:playback-a-\(UUID().uuidString)"
        let didB = "did:plc:playback-b-\(UUID().uuidString)"
        let signerA = try KeychainSigner.create(kind: .software)
        let signerB = try KeychainSigner.create(kind: .software)
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
            try? KeychainSigner.delete(keyID: signerA.keyID)
            try? KeychainSigner.delete(keyID: signerB.keyID)
            try? KeyringStore.delete(forDID: didA)
            try? KeyringStore.delete(forDID: didB)
        }
        _ = try KeyringStore.createAndSave(forDID: didA)
        _ = try KeyringStore.createAndSave(forDID: didB)
        let prefs = Preferences(defaults: defaults)
        let scheduler = ReminderScheduler(center: SuspendingReminderCenter())
        let store = WaffleStore(
            preferences: prefs,
            rootCacheDir: root,
            reminderScheduler: scheduler,
            groupHost: nil
        )
        let reauth = ReauthRecorder()

        await store.startLive(
            session: storedSession(did: didA, keyID: signerA.keyID),
            sessionGeneration: 1,
            onSessionRotated: { _, _ in },
            onReauthRequired: { message in reauth.record(didA, message: message) }
        )
        guard let contextA = store.currentRemotePlaybackContext() else {
            await store.stop()
            Issue.record("no playback context for account A")
            return
        }
        await store.startLive(
            session: storedSession(did: didB, keyID: signerB.keyID),
            sessionGeneration: 2,
            onSessionRotated: { _, _ in },
            onReauthRequired: { message in reauth.record(didB, message: message) }
        )
        guard let contextB = store.currentRemotePlaybackContext() else {
            await store.stop()
            Issue.record("no playback context for account B")
            return
        }

        // Late error from account A's old segment fetch must be ignored.
        await store.handleRemotePlaybackError(
            NSError(domain: "test", code: 1),
            context: contextA,
            isReauthRequired: true
        )
        #expect(reauth.count(for: didA) == 0)
        #expect(reauth.count(for: didB) == 0)
        #expect(store.activeAccountDID == didB)

        // The current account's own reauth error still routes normally.
        await store.handleRemotePlaybackError(
            NSError(domain: "test", code: 1),
            context: contextB,
            isReauthRequired: true
        )
        #expect(reauth.count(for: didB) == 1)
        await store.stop()
    }
}

private struct TestSignal: @unchecked Sendable {
    private let semaphore = DispatchSemaphore(value: 0)

    func signal() {
        semaphore.signal()
    }

    func wait() {
        semaphore.wait()
    }
}

private enum FakeKeyError: Error, Equatable, Sendable {
    case transient
    case unknown
}

private actor FakeAccountKeyBackend: AccountKeyBackend {
    private var backup: RemoteKeyBackupLookup
    private var lookupFailures: [FakeKeyError] = []
    private var declarationFailures: [FakeKeyError] = []
    private var declarationCalls = 0
    private var backupPublishes: [Data] = []
    private var memberPublishes: [String] = []
    private var blockLookup = false
    private var lookupCalls = 0
    private var lookupBlocked: CheckedContinuation<Void, Never>?
    private var lookupRelease: CheckedContinuation<Void, Never>?
    private var lookupWaiting: CheckedContinuation<Void, Never>?
    private var blockDeclaration = false
    private var declarationBlocked: CheckedContinuation<Void, Never>?
    private var declarationRelease: CheckedContinuation<Void, Never>?
    private var declarationWaiting: CheckedContinuation<Void, Never>?

    init(backup: RemoteKeyBackupLookup) {
        self.backup = backup
    }

    func failNextLookup() {
        lookupFailures.append(.transient)
    }

    func lookupCount() -> Int {
        lookupCalls
    }

    func armLookupBlock() {
        blockLookup = true
    }

    func waitForLookupBlocked() async {
        if let lookupWaiting {
            self.lookupWaiting = nil
            lookupWaiting.resume(returning: ())
            return
        }
        if let lookupBlocked {
            self.lookupBlocked = nil
            lookupBlocked.resume(returning: ())
            return
        }
        await withCheckedContinuation { continuation in
            lookupWaiting = continuation
        }
    }

    func releaseLookupBlock() {
        lookupRelease?.resume()
        lookupRelease = nil
    }

    func armDeclarationBlock() {
        blockDeclaration = true
    }

    func waitForDeclarationBlocked() async {
        if let declarationWaiting {
            self.declarationWaiting = nil
            declarationWaiting.resume(returning: ())
            return
        }
        if let declarationBlocked {
            self.declarationBlocked = nil
            declarationBlocked.resume(returning: ())
            return
        }
        await withCheckedContinuation { continuation in
            declarationWaiting = continuation
        }
    }

    func releaseDeclarationBlock() {
        declarationRelease?.resume()
        declarationRelease = nil
    }

    func failNextDeclaration() {
        declarationFailures.append(.transient)
    }

    func declarationCount() -> Int { declarationCalls }
    func publishedBackups() -> [Data] { backupPublishes }
    func publishedMembers() -> [String] { memberPublishes }

    func lookupKeyBackup() async throws -> RemoteKeyBackupLookup {
        lookupCalls += 1
        if blockLookup {
            blockLookup = false
            if let lookupWaiting {
                self.lookupWaiting = nil
                lookupWaiting.resume(returning: ())
            } else {
                await withCheckedContinuation { continuation in
                    lookupBlocked = continuation
                }
            }
            await withCheckedContinuation { continuation in
                lookupRelease = continuation
            }
        }
        if !lookupFailures.isEmpty {
            throw lookupFailures.removeFirst()
        }
        return backup
    }

    func publishDeclaration() async throws {
        declarationCalls += 1
        if blockDeclaration {
            blockDeclaration = false
            if let declarationWaiting {
                self.declarationWaiting = nil
                declarationWaiting.resume(returning: ())
            } else {
                await withCheckedContinuation { continuation in
                    declarationBlocked = continuation
                }
            }
            await withCheckedContinuation { continuation in
                declarationRelease = continuation
            }
        }
        if !declarationFailures.isEmpty {
            throw declarationFailures.removeFirst()
        }
    }

    func publishKeyBackup(_ backupJSON: Data) async throws {
        backupPublishes.append(backupJSON)
        backup = .found(backupJSON)
    }

    func publishMemberKey(conversationID: String) async throws {
        memberPublishes.append(conversationID)
    }
}

private actor SuspendingReminderCenter: ReminderNotificationCenter {
    private var status: UNAuthorizationStatus = .authorized
    private var scheduled: [String: DateComponents] = [:]
    private var blockNextAdd = false
    private var blockedIdentifier: String?
    private var waitingForBlock: CheckedContinuation<String, Never>?
    private var blockedRelease: CheckedContinuation<Void, Never>?

    func armBlockNextAdd() {
        blockNextAdd = true
    }

    func seedPending(_ identifiers: [String]) {
        for identifier in identifiers {
            scheduled[identifier] = DateComponents(hour: 9, minute: 0)
        }
    }

    func waitForBlockedAdd() async -> String {
        if let blockedIdentifier {
            self.blockedIdentifier = nil
            return blockedIdentifier
        }
        return await withCheckedContinuation { continuation in
            waitingForBlock = continuation
        }
    }

    func releaseBlockedAdd() {
        blockedRelease?.resume()
        blockedRelease = nil
    }

    func authorizationStatus() async -> UNAuthorizationStatus {
        status
    }

    func requestAuthorization() async -> Bool {
        status == .authorized
    }

    func pendingIdentifiers() async -> [String] {
        Array(scheduled.keys)
    }

    func removePending(identifiers: [String]) async {
        for id in identifiers {
            scheduled.removeValue(forKey: id)
        }
    }

    func addCalendarReminder(
        identifier: String,
        title: String,
        body: String,
        dateMatching: DateComponents
    ) async throws {
        if blockNextAdd {
            blockNextAdd = false
            if let waitingForBlock {
                self.waitingForBlock = nil
                waitingForBlock.resume(returning: identifier)
            } else {
                blockedIdentifier = identifier
            }
            await withCheckedContinuation { continuation in
                blockedRelease = continuation
            }
        }
        scheduled[identifier] = dateMatching
    }
}

@MainActor
private final class ReauthRecorder {
    private var messages: [String: [String]] = [:]

    func record(_ did: String, message: String) {
        messages[did, default: []].append(message)
    }

    func count(for did: String) -> Int {
        messages[did]?.count ?? 0
    }
}
