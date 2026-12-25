import CoreGraphics
import Foundation
import Synchronization
import Testing
import UserNotifications
import WaffleCore
@testable import Waffle

@Suite(.serialized)
struct LiveIntegrationTests {
    private func tempRoot() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-tests-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    private func makeSession(did: String, keyID: String) -> StoredSession {
        let raw = MobileSession()
        raw.did = did
        raw.pdsurl = "https://pds.example.com"
        raw.issuer = "https://pds.example.com"
        raw.clientID = OAuthConfig.clientID
        raw.scope = "atproto transition:generic"
        raw.accessToken = "access-token"
        raw.refreshToken = "refresh-token"
        raw.expiresAtUnix = Int64(Date().addingTimeInterval(3600).timeIntervalSince1970)
        raw.dPoPNonce = "nonce-1"
        return StoredSession(session: raw, dpopKeyID: keyID)
    }

    // MARK: - Account-safe cache & preferences isolation

    @Test func accountCachesAreIsolatedAndClearable() throws {
        let root = try tempRoot()
        defer { try? FileManager.default.removeItem(at: root) }

        let dirA = AccountStorage.cacheDirectory(forDID: "did:plc:alice", under: root)
        let dirB = AccountStorage.cacheDirectory(forDID: "did:plc:bob", under: root)
        let demo = AccountStorage.demoCacheDirectory(under: root)

        #expect(dirA != dirB)
        #expect(dirA != demo)
        #expect(dirB != demo)

        try AccountStorage.ensureDirectory(dirA)
        try AccountStorage.ensureDirectory(dirB)
        try Data("a".utf8).write(to: dirA.appending(path: "cache.json"))
        try Data("b".utf8).write(to: dirB.appending(path: "cache.json"))

        AccountStorage.clearCache(forDID: "did:plc:alice", under: root)
        #expect(!FileManager.default.fileExists(atPath: dirA.path(percentEncoded: false)))
        #expect(FileManager.default.fileExists(atPath: dirB.appending(path: "cache.json").path(percentEncoded: false)))
    }

    @Test @MainActor func preferencesScopeProfileStateByAccountAndNeverLeakDemoDefaults() {
        let suiteName = "app.waffle.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer { defaults.removePersistentDomain(forName: suiteName) }

        let prefs = Preferences(defaults: defaults)
        // Real account starts empty, never seeded with demo "Robin".
        prefs.setAccount(did: "did:plc:alice", isDemo: false)
        #expect(prefs.displayName == "")
        #expect(prefs.photoData == nil)
        #expect(prefs.blueskyImportDismissed == false)

        prefs.displayName = "Alice"
        prefs.photoData = Data([0xFF, 0xD8, 0xFF])
        prefs.photoCID = "bafkrei-alice-avatar"
        prefs.blueskyImportDismissed = true

        // Switching to Bob does not see Alice's profile state.
        prefs.setAccount(did: "did:plc:bob", isDemo: false)
        #expect(prefs.displayName == "")
        #expect(prefs.photoData == nil)
        #expect(prefs.photoCID == "")
        #expect(prefs.blueskyImportDismissed == false)
        prefs.setAccount(did: "did:plc:alice", isDemo: false)
        #expect(prefs.photoCID == "bafkrei-alice-avatar")
        prefs.setAccount(did: "did:plc:bob", isDemo: false)

        // Explicit demo mode keeps the "Robin" default.
        prefs.setAccount(did: WaffleStore.demoViewerDID, isDemo: true)
        #expect(prefs.displayName == "Robin")

        // Clearing Alice removes her persisted profile state.
        prefs.clearAccount(did: "did:plc:alice")
        prefs.setAccount(did: "did:plc:alice", isDemo: false)
        #expect(prefs.displayName == "")
        #expect(prefs.photoData == nil)
        #expect(prefs.photoCID == "")
        #expect(prefs.blueskyImportDismissed == false)
    }

    // MARK: - Keyring initialization, persistence & recovery

    @Test func keyringPersistsPerAccountAndRecoversWithPassphrase() throws {
        let didA = "did:plc:test-a-\(UUID().uuidString)"
        let didB = "did:plc:test-b-\(UUID().uuidString)"
        defer {
            try? KeyringStore.delete(forDID: didA)
            try? KeyringStore.delete(forDID: didB)
        }

        let createdA = try KeyringStore.createAndSave(forDID: didA)
        let reloadedA = try #require(try KeyringStore.load(forDID: didA))
        #expect(!createdA.activeKeyID().isEmpty)
        #expect(createdA.activeKeyID() == reloadedA.activeKeyID())

        let createdB = try KeyringStore.createAndSave(forDID: didB)
        #expect(createdB.activeKeyID() != createdA.activeKeyID())

        let backupJSON = try KeyringStore.sealPassphraseBackup(forDID: didA, passphrase: "correct horse battery staple")
        try KeyringStore.delete(forDID: didA)
        #expect(try KeyringStore.load(forDID: didA) == nil)

        let restoredA = try KeyringStore.restore(
            forDID: didA,
            passphrase: "correct horse battery staple",
            backupJSON: backupJSON
        )
        #expect(restoredA.activeKeyID() == createdA.activeKeyID())
    }

    // MARK: - Live vs Demo separation

    @Test func liveClientStartsEmptyWithoutSampleDataAndBlocksAddLocalWaffle() async throws {
        let root = try tempRoot()
        defer { try? FileManager.default.removeItem(at: root) }

        let did = "did:plc:live-\(UUID().uuidString)"
        let signer = try KeychainSigner.create(kind: .software)
        let keyring = try KeyringStore.createAndSave(forDID: did)
        defer {
            try? KeychainSigner.delete(keyID: signer.keyID)
            try? KeyringStore.delete(forDID: did)
        }

        let session = makeSession(did: did, keyID: signer.keyID)
        let listener = CoreListenerBridge(
            dpopKeyID: signer.keyID,
            onSessionChanged: { _ in },
            onDataChanged: { _ in }
        )

        let core = WaffleCore(rootCacheDir: root)
        let opened = try await core.openLive(
            session: session,
            signer: signer,
            keyring: KeyringHandle(raw: keyring),
            listener: listener,
            now: .now,
            tz: "UTC",
            detailIDs: []
        )

        // Fresh live account has zero conversations — never sample data.
        #expect(opened.snapshot.conversations?.isEmpty == true)
        #expect(opened.snapshot.today?.newWaffles.isEmpty == true)
        #expect(opened.snapshot.today?.yourTurn.isEmpty == true)

        // Live mode must reject AddLocalWaffle so local-only writes are never
        // mistaken for completed network delivery.
        await #expect(throws: CoreError.self) {
            _ = try await core.addDemoLocalWaffle(
                viewerDID: did,
                conversationID: "at:space/did:plc:x/app.sippy.temp.conversation/123",
                localPath: "/tmp/test.mp4",
                now: .now,
                tz: "UTC",
                media: LocalClip.Media(),
                detailIDs: []
            )
        }
        await core.close()
    }

    @Test @MainActor func explicitDemoModeStillWorksAndStopClearsState() async throws {
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
        }

        let prefs = Preferences(defaults: defaults)
        let store = WaffleStore(preferences: prefs, rootCacheDir: root)
        await store.startDemo()

        #expect(store.isDemoMode)
        #expect(!store.conversations.isEmpty)
        #expect(store.today != nil)

        await store.stop()
        #expect(!store.isDemoMode)
        #expect(store.conversations.isEmpty)
        #expect(store.today == nil)
        #expect(store.details.isEmpty)
        #expect(store.pendingUploads.isEmpty)
    }

    // MARK: - Listener bridge & Media models

    @Test func listenerBridgePreservesKeyIDAndForwardsCallbacks() {
        let rotated = Mutex<StoredSession?>(nil)
        let scope = Mutex<String?>(nil)
        let bridge = CoreListenerBridge(
            dpopKeyID: "app.waffle.dpop.test",
            onSessionChanged: { value in rotated.withLock { $0 = value } },
            onDataChanged: { value in scope.withLock { $0 = value } }
        )

        let raw = MobileSession()
        raw.did = "did:plc:alice"
        raw.pdsurl = "https://pds.example.com"
        raw.issuer = "https://pds.example.com"
        raw.clientID = OAuthConfig.clientID
        raw.accessToken = "new-access"
        raw.refreshToken = "new-refresh"
        raw.dPoPNonce = "nonce-2"

        bridge.sessionChanged(raw)
        bridge.dataChanged("all")

        let captured = rotated.withLock { $0 }
        #expect(captured?.did == "did:plc:alice")
        #expect(captured?.accessToken == "new-access")
        #expect(captured?.dpopKeyID == "app.waffle.dpop.test")
        #expect(scope.withLock { $0 } == "all")
    }

    @Test func mediaSegmenterPreservesAspectRatioAndCaps720p() throws {
        // 1080p landscape scales to 1280x720.
        let hd = try MediaSegmenter.computeDimensions(
            naturalSize: CGSize(width: 1920, height: 1080),
            preferredTransform: .identity
        )
        #expect(hd.encodedWidth == 1280)
        #expect(hd.encodedHeight == 720)
        #expect(hd.displayWidth == 1280)
        #expect(hd.displayHeight == 720)

        // 4K sensor rotated 90° (portrait) caps encoded to 1280x720 and display to 720x1280.
        let portrait4K = try MediaSegmenter.computeDimensions(
            naturalSize: CGSize(width: 3840, height: 2160),
            preferredTransform: CGAffineTransform(rotationAngle: .pi / 2)
        )
        #expect(portrait4K.encodedWidth == 1280)
        #expect(portrait4K.encodedHeight == 720)
        #expect(portrait4K.displayWidth == 720)
        #expect(portrait4K.displayHeight == 1280)

        // Sub-720p is never upscaled and remains even.
        let small = try MediaSegmenter.computeDimensions(
            naturalSize: CGSize(width: 361, height: 641),
            preferredTransform: .identity
        )
        #expect(small.encodedWidth == 360)
        #expect(small.encodedHeight == 640)
    }

    @Test func waffleClassifiesRemoteEncryptedVsLocal() {
        let person = Person(id: "did:plc:alice", name: "Alice", handle: "alice.bsky.social", timeZoneID: "UTC", colorHex: 0)
        let remote = Waffle(
            id: "space|did:plc:alice|tid",
            conversationID: "space",
            author: person,
            recordedAt: .now,
            duration: 12,
            fileURL: MediaClip.url(for: ""),
            seen: false,
            mediaKind: .encrypted,
            aspectWidth: 720,
            aspectHeight: 1280
        )
        #expect(remote.isRemoteEncrypted)

        let local = Waffle(
            id: "demo:anna:1",
            conversationID: "anna",
            author: person,
            recordedAt: .now,
            duration: 12,
            fileURL: MediaClip.url(for: "demo:anna.mp4"),
            seen: false,
            mediaKind: .local
        )
        #expect(!local.isRemoteEncrypted)
    }

    @Test func uploadItemReportsTruthfulStatusAndProgress() {
        let uploading = UploadItem(
            id: "job-1",
            conversationID: "conv-1",
            state: .uploading,
            completedSteps: 2,
            totalSteps: 5,
            createdAt: .now,
            lastError: ""
        )
        #expect(uploading.progressFraction == 0.4)
        #expect(uploading.statusLine == "Uploading 2 of 5…")

        let failed = UploadItem(
            id: "job-2",
            conversationID: "conv-1",
            state: .failed,
            completedSteps: 1,
            totalSteps: 5,
            createdAt: .now,
            lastError: "PDS rejected blob"
        )
        #expect(failed.statusLine == "PDS rejected blob")
    }

    // MARK: - SessionAuthority generation & sign-out ordering

    @Test func sessionAuthorityRejectsStaleRotationAfterSignOutOrAccountSwitch() async throws {
        try? SessionStore.delete()
        defer { try? SessionStore.delete() }

        let authority = SessionAuthority()
        let alice = makeSession(did: "did:plc:alice", keyID: "app.waffle.dpop.a")
        let genA = try await authority.activateNewSignIn(alice)

        var aliceRotated = alice
        aliceRotated.accessToken = "alice-rotated"
        #expect(try await authority.persistRotation(aliceRotated, expectedGeneration: genA) == true)
        #expect(try SessionStore.load()?.accessToken == "alice-rotated")

        // Sign out invalidates genA; a late rotation for Alice must NOT resurrect her session.
        try await authority.deactivate()
        #expect(try await authority.persistRotation(aliceRotated, expectedGeneration: genA) == false)
        #expect(try SessionStore.load() == nil)

        // New sign-in as Bob; Alice's stale rotation must NOT overwrite Bob.
        let bob = makeSession(did: "did:plc:bob", keyID: "app.waffle.dpop.b")
        _ = try await authority.activateNewSignIn(bob)
        #expect(try await authority.persistRotation(aliceRotated, expectedGeneration: genA) == false)
        #expect(try SessionStore.load()?.did == "did:plc:bob")
    }

    // MARK: - Upload task metadata & background registry

    @Test func uploadTaskMetadataRoundTripsAndRejectsMalformedTags() {
        let meta = UploadTaskMetadata(uploadID: "job_123", stepIndex: 4)
        #expect(meta.encoded == "job_123|4")
        #expect(UploadTaskMetadata(encoded: "job_123|4") == meta)
        #expect(UploadTaskMetadata(encoded: "job_123") == nil)
        #expect(UploadTaskMetadata(encoded: "|0") == nil)
        #expect(UploadTaskMetadata(encoded: "job|-1") == nil)
        #expect(UploadTaskMetadata(encoded: nil) == nil)
    }

    @Test func backgroundRegistryBuffersEventsDefersCompletionAndIgnoresStaleTokens() async throws {
        let registry = BackgroundUploadRegistry()
        let id = "app.waffle.tests.bg.\(UUID().uuidString)"
        let handlerCalls = Mutex(0)

        registry.handleBackgroundEvents(identifier: id) {
            handlerCalls.withLock { $0 += 1 }
        }
        let token = try #require(registry.activeSessionToken(for: id))

        // Event arrives before coordinator attaches: buffered and handler NOT invoked yet.
        let event = UploadTaskCompletion(
            metadata: UploadTaskMetadata(uploadID: "job-1", stepIndex: 0),
            taskIdentifier: 1,
            statusCode: 200,
            body: Data("{}".utf8),
            dpopNonce: "",
            transportErrorMessage: nil,
            wasCancelled: false
        )
        registry.recordCompletion(event, for: id, sessionToken: token)
        registry.finishBackgroundEvents(for: id, sessionToken: token)
        try? await Task.sleep(for: .milliseconds(30))
        #expect(handlerCalls.withLock { $0 } == 0)

        // Attaching delivers buffered event; handler still waits for markEventProcessed.
        let attached = registry.attach(
            identifier: id,
            customConfiguration: .ephemeral,
            consumer: { _ in }
        )
        #expect(attached.buffered.count == 1)
        #expect(attached.buffered.first?.metadata == UploadTaskMetadata(uploadID: "job-1", stepIndex: 0))
        try? await Task.sleep(for: .milliseconds(30))
        #expect(handlerCalls.withLock { $0 } == 0)

        // Marking processed with wrong token is ignored; right token invokes handler once.
        registry.markEventProcessed(for: id, sessionToken: UUID())
        try? await Task.sleep(for: .milliseconds(30))
        #expect(handlerCalls.withLock { $0 } == 0)

        registry.markEventProcessed(for: id, sessionToken: token)
        try? await Task.sleep(for: .milliseconds(50))
        #expect(handlerCalls.withLock { $0 } == 1)

        // Detach invalidates; stale sessionToken callbacks must NOT recreate a ghost entry.
        registry.detachAndInvalidate(identifier: id)
        registry.recordCompletion(event, for: id, sessionToken: token)
        #expect(registry.activeSessionToken(for: id) == nil)

        // Orphan background entry (no consumer) is cleaned up by detachAllOrphans().
        let orphanID = "app.waffle.tests.orphan.\(UUID().uuidString)"
        let orphanCalls = Mutex(0)
        registry.handleBackgroundEvents(identifier: orphanID) {
            orphanCalls.withLock { $0 += 1 }
        }
        registry.detachAllOrphans()
        try? await Task.sleep(for: .milliseconds(50))
        #expect(orphanCalls.withLock { $0 } == 1)
        #expect(registry.activeSessionToken(for: orphanID) == nil)
    }

    // MARK: - Atomic keyring corruption & legacy migration

    @Test func keyringRejectsCorruptBundleAndMigratesLegacyTwoItemLayout() throws {
        let did = "did:plc:corrupt-\(UUID().uuidString)"
        let legacyDID = "did:plc:legacy-\(UUID().uuidString)"
        let partialDID = "did:plc:partial-\(UUID().uuidString)"
        defer {
            try? KeyringStore.delete(forDID: did)
            try? KeyringStore.delete(forDID: legacyDID)
            try? KeyringStore.delete(forDID: partialDID)
        }

        try Keychain.set(Data("not-json".utf8), service: KeyringStore.bundleService, account: did)
        #expect(throws: KeyringStore.StoreError.corruptedBackup) {
            _ = try KeyringStore.load(forDID: did)
        }
        #expect(throws: KeyringStore.StoreError.corruptedBackup) {
            _ = try KeyringStore.load(forDID: did)
        }

        // Legacy two-item layout migrates cleanly into the atomic bundle.
        var err: NSError?
        let generated = try #require(MobileGenerateKeyring(&err))
        let sealed = try generated.sealBackup(withRecovery: legacyDID)
        try Keychain.set(try #require(sealed.recoveryKey), service: KeyringStore.legacyRecoveryService, account: legacyDID)
        try Keychain.set(try #require(sealed.backupJSON), service: KeyringStore.legacyBackupService, account: legacyDID)
        let migrated = try #require(try KeyringStore.load(forDID: legacyDID))
        #expect(migrated.activeKeyID() == generated.activeKeyID())
        #expect(try Keychain.data(service: KeyringStore.bundleService, account: legacyDID) != nil)
        #expect(try Keychain.data(service: KeyringStore.legacyRecoveryService, account: legacyDID) == nil)

        // Partial legacy pair throws instead of silently replacing keys.
        try Keychain.set(Data([1, 2, 3]), service: KeyringStore.legacyRecoveryService, account: partialDID)
        #expect(throws: KeyringStore.StoreError.incompleteLegacyBackup) {
            _ = try KeyringStore.load(forDID: partialDID)
        }
    }

    // MARK: - Bounded plaintext segment cache & strict segment index

    @Test func boundedSegmentCacheEvictsOldestEntriesAndRejectsOversizedSingleEntry() {
        var cache = BoundedSegmentCache(maxEntries: 2, maxBytes: 10)
        cache.set("seg0.m4s", data: Data(repeating: 1, count: 4))
        cache.set("seg1.m4s", data: Data(repeating: 2, count: 4))
        #expect(cache.count == 2)
        #expect(cache.totalBytes == 8)

        // Touch seg0 so seg1 becomes the oldest.
        _ = cache.get("seg0.m4s")
        cache.set("seg2.m4s", data: Data(repeating: 3, count: 4))

        #expect(cache.count == 2)
        #expect(cache.totalBytes == 8)
        #expect(cache.get("seg1.m4s") == nil)
        #expect(cache.get("seg0.m4s") != nil)
        #expect(cache.get("seg2.m4s") != nil)

        // Single entry larger than maxBytes is never cached.
        cache.set("seg3.m4s", data: Data(repeating: 4, count: 12))
        #expect(cache.get("seg3.m4s") == nil)
        #expect(cache.totalBytes <= 10)
    }

    @Test func encryptedMediaSessionSegmentIndexIsStrict() {
        #expect(EncryptedMediaSession.segmentIndex(named: "seg0.m4s", count: 3) == 0)
        #expect(EncryptedMediaSession.segmentIndex(named: "seg2.m4s", count: 3) == 2)
        #expect(EncryptedMediaSession.segmentIndex(named: "seg3.m4s", count: 3) == nil)
        #expect(EncryptedMediaSession.segmentIndex(named: "seg-1.m4s", count: 3) == nil)
        #expect(EncryptedMediaSession.segmentIndex(named: "seg+1.m4s", count: 3) == nil)
        #expect(EncryptedMediaSession.segmentIndex(named: "seg01.m4s", count: 3) == nil)
        #expect(EncryptedMediaSession.segmentIndex(named: "init.mp4", count: 3) == nil)
    }

    // MARK: - Same-day reminders, denied auth & sign-out clearing

    @Test @MainActor func reminderSchedulerSchedulesSameDayClearsOnDenialAndStoreStop() async throws {
        let fakeCenter = FakeReminderCenter(status: .authorized)
        let scheduler = ReminderScheduler(center: fakeCenter)
        let tz = try #require(TimeZone(identifier: "UTC"))

        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = tz
        let todayMidnight = try #require(cal.date(from: DateComponents(year: 2026, month: 12, day: 25, hour: 0, minute: 0)))
        let eightAM = try #require(cal.date(from: DateComponents(year: 2026, month: 12, day: 25, hour: 8, minute: 0)))
        let nextWeekMidnight = try #require(cal.date(byAdding: .day, value: 7, to: todayMidnight))

        // At 08:00 on a due day with 09:00 reminder, today MUST be scheduled.
        await scheduler.schedule(
            dueDayMidnights: [todayMidnight, nextWeekMidnight],
            minutesFromMidnight: 9 * 60,
            timeZone: tz,
            now: eightAM
        )
        #expect(await fakeCenter.scheduledCount() == 2)

        // Stopping WaffleStore (sign-out) clears pending reminders.
        let root = try tempRoot()
        let suiteName = "app.waffle.tests.reminders.\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suiteName)!
        defer {
            try? FileManager.default.removeItem(at: root)
            defaults.removePersistentDomain(forName: suiteName)
        }
        let store = WaffleStore(preferences: Preferences(defaults: defaults), rootCacheDir: root, reminderScheduler: scheduler)
        await store.startDemo()
        await scheduler.schedule(
            dueDayMidnights: [todayMidnight, nextWeekMidnight],
            minutesFromMidnight: 9 * 60,
            timeZone: tz,
            now: eightAM
        )
        #expect(await fakeCenter.scheduledCount() == 2)
        await store.stop()
        #expect(await fakeCenter.scheduledCount() == 0)

        // If authorization is later revoked, rescheduling clears existing reminders.
        await scheduler.schedule(
            dueDayMidnights: [todayMidnight],
            minutesFromMidnight: 9 * 60,
            timeZone: tz,
            now: eightAM
        )
        #expect(await fakeCenter.scheduledCount() == 1)
        await fakeCenter.setStatus(.denied)
        await scheduler.schedule(
            dueDayMidnights: [todayMidnight],
            minutesFromMidnight: 9 * 60,
            timeZone: tz,
            now: eightAM
        )
        #expect(await fakeCenter.scheduledCount() == 0)
    }
}

private actor FakeReminderCenter: ReminderNotificationCenter {
    private var status: UNAuthorizationStatus
    private var scheduled: [String: DateComponents] = [:]

    init(status: UNAuthorizationStatus) {
        self.status = status
    }

    func setStatus(_ newStatus: UNAuthorizationStatus) {
        status = newStatus
    }

    func scheduledCount() -> Int {
        scheduled.count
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

    func addCalendarReminder(identifier: String, title: String, body: String, dateMatching: DateComponents) async throws {
        scheduled[identifier] = dateMatching
    }
}
