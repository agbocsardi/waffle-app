import Foundation
import Synchronization
import Testing
import WaffleCore
@testable import Waffle

@Suite(.serialized)
struct UploadCoordinatorTests {
    // MARK: - Fakes

    private enum FakeUploadError: Error, LocalizedError, Equatable, Sendable {
        case reauthRequired
        case retryableNonce
        case permanent(String)
        case missing(String)

        var errorDescription: String? {
            switch self {
            case .reauthRequired: "reauth required"
            case .retryableNonce: "use_dpop_nonce"
            case let .permanent(message): message
            case let .missing(message): message
            }
        }
    }

    private static let classifier = CoreErrorClassifier(
        isReauthRequired: { error in
            (error as? FakeUploadError) == .reauthRequired
        },
        isUploadRetryable: { error in
            (error as? FakeUploadError) == .retryableNonce
        }
    )

    private struct Signal: @unchecked Sendable {
        private let semaphore = DispatchSemaphore(value: 0)

        func signal() {
            semaphore.signal()
        }

        func wait() {
            semaphore.wait()
        }
    }

    private enum FakeUploadStep: Equatable {
        case blob(validBody: String)
        case record(validBody: String)
    }

    private struct FakeJobSnapshot {
        let id: String
        let state: String
        let completedSteps: Int
        let done: Bool
    }

    private final class FakeUploadManaging: UploadManaging, @unchecked Sendable {
        private let lock = NSLock()
        private var jobs: [String: (conversationID: String, state: String, steps: [FakeUploadStep], done: [Bool], lastError: String)] = [:]
        private var order: [String] = []
        private var nextID = 1
        private var stepsForNewJob: [FakeUploadStep] = [
            .blob(validBody: "blob-receipt"),
            .record(validBody: "record-receipt"),
        ]
        private var completeCalls: [Int] = []
        private var cancelCalls: [String] = []
        private var retryCalls: [String] = []
        private var eventLog: [String] = []
        private var closeCount = 0
        private var retryError: FakeUploadError?
        private var nextCompleteError: FakeUploadError?
        private var nextUploadRequestError: FakeUploadError?
        private var nextUploadURL: String?

        private var blockPrepare = false
        private var prepareEntered: Signal?
        private var prepareRelease: Signal?
        private var blockNextComplete = false
        private var completeEntered: Signal?
        private var completeRelease: Signal?

        func setSteps(_ steps: [FakeUploadStep]) {
            lock.lock()
            stepsForNewJob = steps
            lock.unlock()
        }

        func blockNextPrepare(entered: Signal, release: Signal) {
            lock.lock()
            blockPrepare = true
            prepareEntered = entered
            prepareRelease = release
            lock.unlock()
        }

        func blockNextCompletion(entered: Signal, release: Signal) {
            lock.lock()
            blockNextComplete = true
            completeEntered = entered
            completeRelease = release
            lock.unlock()
        }

        func setNextCompleteError(_ error: FakeUploadError?) {
            lock.lock()
            nextCompleteError = error
            lock.unlock()
        }

        func setNextUploadRequestError(_ error: FakeUploadError?) {
            lock.lock()
            nextUploadRequestError = error
            lock.unlock()
        }

        func setNextUploadURL(_ value: String?) {
            lock.lock()
            nextUploadURL = value
            lock.unlock()
        }

        func completeCallSteps() -> [Int] {
            lock.lock()
            defer { lock.unlock() }
            return completeCalls
        }

        func currentCancelCalls() -> [String] {
            lock.lock()
            defer { lock.unlock() }
            return cancelCalls
        }

        func currentRetryCalls() -> [String] {
            lock.lock()
            defer { lock.unlock() }
            return retryCalls
        }

        func currentEvents() -> [String] {
            lock.lock()
            defer { lock.unlock() }
            return eventLog
        }

        func currentCloseCount() -> Int {
            lock.lock()
            defer { lock.unlock() }
            return closeCount
        }

        func job(_ id: String) -> FakeJobSnapshot? {
            lock.lock()
            defer { lock.unlock() }
            guard let job = jobs[id] else { return nil }
            return FakeJobSnapshot(
                id: id,
                state: job.state,
                completedSteps: job.done.filter { $0 }.count,
                done: job.done.allSatisfy { $0 }
            )
        }

        func attachKeyring(_ keyring: MobileKeyring) {}

        func setGroupHost(_ host: String?) throws {}

        func prepareSend(
            conversationID: String,
            stagingDir: String,
            aspectWidth: Int64,
            aspectHeight: Int64,
            metadataJSON: Data?
        ) throws -> String {
            lock.lock()
            let shouldBlock = blockPrepare
            let entered = prepareEntered
            let release = prepareRelease
            blockPrepare = false
            prepareEntered = nil
            prepareRelease = nil
            lock.unlock()
            if shouldBlock {
                entered?.signal()
                release?.wait()
            }
            lock.lock()
            let id = "job\(nextID)"
            nextID += 1
            let steps = stepsForNewJob
            jobs[id] = (
                conversationID: conversationID,
                state: "pending",
                steps: steps,
                done: Array(repeating: false, count: steps.count),
                lastError: ""
            )
            order.append(id)
            eventLog.append("prepare:\(id)")
            lock.unlock()
            return id
        }

        func uploadRequest(_ uploadID: String) throws -> UploadRequestSpec {
            lock.lock()
            defer { lock.unlock() }
            if let injected = nextUploadRequestError {
                nextUploadRequestError = nil
                throw injected
            }
            guard let job = jobs[uploadID] else {
                throw FakeUploadError.missing("unknown upload")
            }
            if job.state == "failed" {
                throw FakeUploadError.permanent(job.lastError)
            }
            guard let index = job.done.firstIndex(of: false) else {
                throw FakeUploadError.missing("no remaining steps")
            }
            let overrideURL = nextUploadURL
            nextUploadURL = nil
            return UploadRequestSpec(
                method: "POST",
                url: overrideURL ?? "https://pds.invalid/upload/\(uploadID)/\(index)",
                contentType: "application/octet-stream",
                authorization: "DPoP access",
                dPoP: "proof",
                bodyPath: "",
                bodyBytes: Data("body".utf8),
                stepIndex: index,
                totalSteps: job.steps.count
            )
        }

        func completeUploadStep(
            uploadID: String,
            stepIndex: Int,
            status: Int,
            body: Data,
            dpopNonce: String
        ) throws -> Bool {
            lock.lock()
            completeCalls.append(stepIndex)
            let shouldBlock = blockNextComplete
            let entered = completeEntered
            let release = completeRelease
            if shouldBlock {
                blockNextComplete = false
                completeEntered = nil
                completeRelease = nil
            }
            lock.unlock()

            if shouldBlock {
                entered?.signal()
                release?.wait()
            }

            lock.lock()
            let injected = nextCompleteError
            nextCompleteError = nil
            lock.unlock()
            if let injected {
                throw injected
            }

            lock.lock()
            defer { lock.unlock() }
            guard var job = jobs[uploadID] else {
                throw FakeUploadError.missing("unknown upload")
            }
            if job.state == "failed" {
                throw FakeUploadError.permanent(job.lastError)
            }
            guard stepIndex >= 0, stepIndex < job.steps.count else {
                throw FakeUploadError.permanent("step out of range")
            }
            if job.done[stepIndex] {
                return job.done.allSatisfy { $0 }
            }
            guard let firstIncomplete = job.done.firstIndex(of: false), firstIncomplete == stepIndex else {
                throw FakeUploadError.permanent("out of order step \(stepIndex)")
            }
            let validBody: String
            switch job.steps[stepIndex] {
            case .blob(let expected): validBody = expected
            case .record(let expected): validBody = expected
            }
            let bodyString = String(decoding: body, as: UTF8.self)
            guard status >= 200, status < 300 else {
                job.state = "failed"
                job.lastError = "HTTP \(status)"
                jobs[uploadID] = job
                throw FakeUploadError.permanent(job.lastError)
            }
            guard bodyString == validBody else {
                job.state = "failed"
                job.lastError = "receipt mismatch"
                jobs[uploadID] = job
                throw FakeUploadError.permanent(job.lastError)
            }
            job.done[stepIndex] = true
            if case .record = job.steps[stepIndex] {
                job.state = "done"
                jobs[uploadID] = job
                eventLog.append("done:\(uploadID)")
                return true
            }
            jobs[uploadID] = job
            return job.done.allSatisfy { $0 }
        }

        func retryUpload(_ uploadID: String) throws {
            lock.lock()
            defer { lock.unlock() }
            if let retryError {
                throw retryError
            }
            guard var job = jobs[uploadID] else {
                throw FakeUploadError.missing("unknown upload")
            }
            retryCalls.append(uploadID)
            eventLog.append("retry:\(uploadID)")
            guard let next = job.done.firstIndex(of: false) else {
                job.state = "done"
                jobs[uploadID] = job
                return
            }
            job.lastError = ""
            switch job.steps[next] {
            case .record:
                job.state = "publishing"
            case .blob:
                job.state = job.done.contains(true) ? "uploading" : "pending"
            }
            jobs[uploadID] = job
        }

        func pendingUploads() -> [UploadJobSnapshot] {
            lock.lock()
            defer { lock.unlock() }
            return order.compactMap { id in
                guard let job = jobs[id], job.state != "done" else { return nil }
                return UploadJobSnapshot(
                    id: id,
                    conversationID: job.conversationID,
                    state: job.state,
                    completedSteps: job.done.filter { $0 }.count,
                    totalSteps: job.steps.count,
                    createdAtMs: 0,
                    lastError: job.lastError
                )
            }
        }

        func cancelUpload(_ uploadID: String) throws {
            lock.lock()
            defer { lock.unlock() }
            cancelCalls.append(uploadID)
            eventLog.append("cancel:\(uploadID)")
            jobs.removeValue(forKey: uploadID)
            order.removeAll { $0 == uploadID }
        }

        func close() {
            lock.lock()
            defer { lock.unlock() }
            closeCount += 1
            eventLog.append("close")
        }
    }

    private final class FakeUploadSessionDriver: UploadSessionDriving, @unchecked Sendable {
        private struct State {
            var started: [UploadURLRequest] = []
            var active: [UploadActiveTask] = []
            var nextTaskID = 100
            var detachedCount = 0
            var cancellations: [String] = []
            var attachments = 0
            var buffered: [UploadTaskCompletion] = []
        }

        private let state = Mutex(State())

        func buffer(_ event: UploadTaskCompletion) {
            state.withLock { $0.buffered.append(event) }
        }

        func attach(consumer: @escaping @Sendable (UploadTaskCompletion) -> Void) async -> [UploadTaskCompletion] {
            state.withLock { state in
                state.attachments += 1
                let pending = state.buffered
                state.buffered.removeAll()
                return pending
            }
        }

        func acknowledge(_ event: UploadTaskCompletion) async {}

        func activeTasks() async -> [UploadActiveTask] {
            state.withLock { $0.active }
        }

        func startTask(_ request: UploadURLRequest) async throws -> Int {
            state.withLock { state in
                let id = state.nextTaskID
                state.nextTaskID += 1
                state.started.append(request)
                state.active.append(UploadActiveTask(metadata: request.metadata, taskIdentifier: id))
                return id
            }
        }

        func cancel(uploadID: String) async {
            state.withLock { state in
                state.cancellations.append(uploadID)
                state.active.removeAll { $0.metadata.uploadID == uploadID }
            }
        }

        func detach() async {
            state.withLock { state in
                state.detachedCount += 1
                state.active.removeAll()
            }
        }

        func startedSteps() -> [(uploadID: String, step: Int)] {
            state.withLock { state in
                state.started.map { ($0.metadata.uploadID, $0.metadata.stepIndex) }
            }
        }

        func startedMetadata() -> [UploadTaskMetadata] {
            state.withLock { $0.started.map(\.metadata) }
        }

        func activeSnapshots() -> [UploadActiveTask] {
            state.withLock { $0.active }
        }

        func attachmentCount() -> Int {
            state.withLock { $0.attachments }
        }

        func makeCompletion(
            step: Int,
            statusCode: Int,
            body: String,
            removeActive: Bool
        ) -> UploadTaskCompletion? {
            state.withLock { state in
                guard let index = state.active.firstIndex(where: { $0.metadata.stepIndex == step }) else {
                    return nil
                }
                let task = state.active[index]
                if removeActive {
                    state.active.remove(at: index)
                }
                return UploadTaskCompletion(
                    metadata: task.metadata,
                    taskIdentifier: task.taskIdentifier,
                    statusCode: statusCode,
                    body: Data(body.utf8),
                    dpopNonce: "",
                    transportErrorMessage: nil,
                    wasCancelled: false
                )
            }
        }

        func makeCompletion(
            uploadID: String,
            step: Int,
            taskIdentifier: Int,
            statusCode: Int,
            body: String
        ) -> UploadTaskCompletion {
            UploadTaskCompletion(
                metadata: UploadTaskMetadata(uploadID: uploadID, stepIndex: step),
                taskIdentifier: taskIdentifier,
                statusCode: statusCode,
                body: Data(body.utf8),
                dpopNonce: "",
                transportErrorMessage: nil,
                wasCancelled: false
            )
        }
    }

    private struct Harness {
        let coordinator: UploadCoordinator
        let coordinatorHandle: CoordinatorHandle
        let bridge: CoreListenerBridge
        let signer: KeychainSigner
        let cacheDir: URL
        let fakeManager: FakeUploadManaging
        let driver: FakeUploadSessionDriver
    }

    private func makeHarness(
        maxRetryAttempts: Int = 6,
        retryDelayProvider: @escaping @Sendable (Int, Bool) -> TimeInterval = { attempt, immediate in
            immediate && attempt <= 2
                ? 0.25
                : min(30.0, pow(2.0, Double(attempt - 1)))
        },
        onUploadCompleted: @escaping @Sendable () -> Void = {},
        onReauthRequired: @escaping @Sendable () -> Void = {}
    ) throws -> Harness {
        let cacheDir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-upload-tests-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: cacheDir, withIntermediateDirectories: true)
        let signer = try KeychainSigner.create(kind: .software)
        let did = "did:plc:uploadtest-\(UUID().uuidString)"
        let raw = MobileSession()
        raw.did = did
        raw.pdsurl = "https://pds.invalid"
        raw.issuer = "https://pds.invalid"
        raw.clientID = OAuthConfig.clientID
        raw.scope = "atproto transition:generic"
        raw.accessToken = "access"
        raw.refreshToken = "refresh"
        raw.expiresAtUnix = Int64(Date().addingTimeInterval(3600).timeIntervalSince1970)
        raw.dPoPNonce = ""
        let bridge = CoreListenerBridge(
            dpopKeyID: signer.keyID,
            onSessionChanged: { _ in },
            onDataChanged: { _ in }
        )
        var error: NSError?
        guard let rawCoordinator = MobileNewSessionCoordinator(raw, signer, bridge, &error) else {
            try? KeychainSigner.delete(keyID: signer.keyID)
            throw error ?? CoreError.unavailable("coordinator")
        }
        let handle = CoordinatorHandle(raw: rawCoordinator, dpopKeyID: signer.keyID)
        let fakeManager = FakeUploadManaging()
        let driver = FakeUploadSessionDriver()
        let coordinator = UploadCoordinator(
            coordinator: handle,
            keyring: nil,
            cacheDir: cacheDir,
            listener: bridge,
            groupHost: nil,
            sessionIdentifier: "app.waffle.tests.upload.\(UUID().uuidString)",
            registry: BackgroundUploadRegistry(),
            managerFactory: { _, _, _, _ in fakeManager },
            sessionDriverFactory: { _, _, _ in driver },
            classifier: Self.classifier,
            maxRetryAttempts: maxRetryAttempts,
            retryDelayProvider: retryDelayProvider,
            onJobsChanged: { _ in },
            onUploadCompleted: onUploadCompleted,
            onReauthRequired: onReauthRequired
        )
        return Harness(
            coordinator: coordinator,
            coordinatorHandle: handle,
            bridge: bridge,
            signer: signer,
            cacheDir: cacheDir,
            fakeManager: fakeManager,
            driver: driver
        )
    }

    private func tearDown(_ harness: Harness) async {
        await harness.coordinator.close()
        harness.coordinatorHandle.close()
        try? KeychainSigner.delete(keyID: harness.signer.keyID)
        try? FileManager.default.removeItem(at: harness.cacheDir)
    }

    private let conversationID = "at://did:plc:owner/space/app.sippy.temp.conversation/3k7x2ab3cd4ef"

    private func stagingDir() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appending(path: "waffle-stage-fake-\(UUID().uuidString)", directoryHint: .isDirectory)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }

    // MARK: - Duplicate completion / step boundary

    @Test func concurrentDuplicateCompletionAdvancesOnceAndNeverPublishesFromBlobReceipt() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator

        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        #expect(driver.startedSteps().map { $0.step } == [0])

        let entered = Signal()
        let release = Signal()
        manager.blockNextCompletion(entered: entered, release: release)
        let firstEvent = try #require(
            driver.makeCompletion(step: 0, statusCode: 200, body: "blob-receipt", removeActive: true)
        )
        let firstTask = Task { await coordinator.handleCompletion(firstEvent) }
        entered.wait()

        let duplicate = driver.makeCompletion(
            uploadID: uploadID,
            step: 0,
            taskIdentifier: 9_999,
            statusCode: 200,
            body: "blob-receipt"
        )
        let duplicateTask = Task { await coordinator.handleCompletion(duplicate) }
        try? await Task.sleep(for: .milliseconds(50))
        // The per-upload gate holds the duplicate until the first completion ends.
        #expect(manager.completeCallSteps() == [0])
        release.signal()
        await firstTask.value
        await duplicateTask.value

        // Both completions reached the Go-boundary seam with their explicit step;
        // only the first advanced and exactly one next-step task started.
        #expect(manager.completeCallSteps() == [0, 0])
        #expect(driver.startedSteps().map { $0.step } == [0, 1])
        let active = driver.activeSnapshots()
        #expect(active.count == 1)
        #expect(active.first?.metadata.stepIndex == 1)
        let jobAfterBlob = try #require(manager.job(uploadID))
        #expect(jobAfterBlob.state != "done")
        #expect(jobAfterBlob.completedSteps == 1)

        // A blob receipt must never complete the record step.
        let badRecord = try #require(
            driver.makeCompletion(step: 1, statusCode: 200, body: "blob-receipt", removeActive: true)
        )
        await coordinator.handleCompletion(badRecord)
        let failed = try #require(manager.job(uploadID))
        #expect(failed.state == "failed")
        #expect(failed.completedSteps == 1)
        #expect(!failed.done)

        // Retry UI path resets the persisted failed job and restarts the step.
        await coordinator.retryUpload(uploadID)
        #expect(manager.currentRetryCalls() == [uploadID])
        #expect(driver.startedSteps().map { $0.step } == [0, 1, 1])
        let retried = try #require(manager.job(uploadID))
        #expect(retried.state != "failed")
        await tearDown(harness)
    }

    @Test func reconcilePreservesCompletionReservationAndDrivesNextStep() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        _ = uploadID
        let entered = Signal()
        let release = Signal()
        manager.blockNextCompletion(entered: entered, release: release)
        // Keep the task listed as active while its completion is being processed,
        // matching URLSession's allTasks view during the delegate callback.
        let event = try #require(
            driver.makeCompletion(step: 0, statusCode: 200, body: "blob-receipt", removeActive: false)
        )
        let completionTask = Task { await coordinator.handleCompletion(event) }
        entered.wait()
        let resumeTask = Task { await coordinator.resumePendingUploads() }
        try? await Task.sleep(for: .milliseconds(50))
        release.signal()
        await completionTask.value
        await resumeTask.value

        #expect(driver.startedSteps().map { $0.step } == [0, 1])
        let active = driver.activeSnapshots()
        #expect(active.count == 1)
        #expect(active.first?.metadata.stepIndex == 1)
        await tearDown(harness)
    }

    // MARK: - Cancellation across close / account transition

    @Test func enqueueDuringCloseCancelsPersistedJobBeforeManagerClose() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let coordinator = harness.coordinator
        let entered = Signal()
        let release = Signal()
        manager.blockNextPrepare(entered: entered, release: release)

        let enqueueTask = Task { () -> Result<String, Error> in
            do {
                let id = try await coordinator.enqueue(
                    conversationID: self.conversationID,
                    stagingDir: try self.stagingDir(),
                    aspectWidth: 720,
                    aspectHeight: 1280
                )
                return .success(id)
            } catch {
                return .failure(error)
            }
        }
        entered.wait()
        let closeTask = Task { await coordinator.close() }
        try? await Task.sleep(for: .milliseconds(50))
        #expect(manager.currentCloseCount() == 0)
        release.signal()
        let result = await enqueueTask.value
        await closeTask.value

        if case .success = result {
            Issue.record("enqueue must cancel when the account closed during preparation")
        }
        #expect(manager.currentCloseCount() == 1)
        let events = manager.currentEvents()
        let cancelIndex = try #require(events.firstIndex(where: { $0.hasPrefix("cancel:") }))
        let closeIndex = try #require(events.firstIndex(of: "close"))
        #expect(cancelIndex < closeIndex)
        #expect(harness.driver.startedMetadata().isEmpty)
        await tearDown(harness)
    }

    @Test func cancelAfterCloseStillCancelsJobThroughRetiredManager() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let coordinator = harness.coordinator
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        await coordinator.close()
        await coordinator.cancelUpload(uploadID)
        #expect(manager.currentCancelCalls().contains(uploadID))
        #expect(manager.job(uploadID) == nil)
        await tearDown(harness)
    }

    // MARK: - Reauth classification and explicit failed retry

    @Test func reauthCompletionCallsOnReauthWithoutRetryLoop() async throws {
        let reauthCount = Mutex(0)
        let harness = try makeHarness(onReauthRequired: {
            reauthCount.withLock { $0 += 1 }
        })
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        manager.setNextCompleteError(.reauthRequired)
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        let event = try #require(
            driver.makeCompletion(step: 0, statusCode: 401, body: "invalid_token", removeActive: true)
        )
        await coordinator.handleCompletion(event)
        try? await Task.sleep(for: .milliseconds(120))
        #expect(reauthCount.withLock { $0 } == 1)
        #expect(driver.startedSteps().map { $0.step } == [0])
        #expect(manager.completeCallSteps() == [0])
        let job = try #require(manager.job(uploadID))
        #expect(job.state != "failed")
        await tearDown(harness)
    }

    @Test func permanentFailureStaysFailedUntilExplicitRetryResetsIt() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        let bad = try #require(
            driver.makeCompletion(step: 0, statusCode: 403, body: "forbidden", removeActive: true)
        )
        await coordinator.handleCompletion(bad)
        let failed = try #require(manager.job(uploadID))
        #expect(failed.state == "failed")
        // No automatic retry loop for a permanent failure.
        try? await Task.sleep(for: .milliseconds(120))
        #expect(driver.startedSteps().map { $0.step } == [0])

        // Explicit RetryUpload resets persisted failed state and drives step 0.
        await coordinator.retryUpload(uploadID)
        #expect(manager.currentRetryCalls() == [uploadID])
        #expect(driver.startedSteps().map { $0.step } == [0, 0])
        let retried = try #require(manager.job(uploadID))
        #expect(retried.state != "failed")
        await tearDown(harness)
    }
    @Test func retryExhaustionMarksJobFailedUntilExplicitRetry() async throws {
        let harness = try makeHarness(maxRetryAttempts: 1, retryDelayProvider: { _, _ in 0 })
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )

        manager.setNextCompleteError(.retryableNonce)
        let first = try #require(
            driver.makeCompletion(step: 0, statusCode: 401, body: "use_dpop_nonce", removeActive: true)
        )
        await coordinator.handleCompletion(first)
        var secondTaskStarted = false
        for _ in 0..<50 {
            if driver.startedSteps().count == 2 {
                secondTaskStarted = true
                break
            }
            try? await Task.sleep(for: .milliseconds(5))
        }
        #expect(secondTaskStarted)
        #expect(driver.startedSteps().map { $0.step } == [0, 0])

        manager.setNextCompleteError(.retryableNonce)
        let second = try #require(
            driver.makeCompletion(step: 0, statusCode: 401, body: "use_dpop_nonce", removeActive: true)
        )
        await coordinator.handleCompletion(second)
        let failed = try #require(await coordinator.pendingItems().first { $0.id == uploadID })
        #expect(failed.state == .failed)
        #expect(!failed.lastError.isEmpty)
        #expect(driver.startedSteps().map { $0.step } == [0, 0])

        await coordinator.retryUpload(uploadID)
        let retried = try #require(await coordinator.pendingItems().first { $0.id == uploadID })
        #expect(retried.state != .failed)
        #expect(driver.startedSteps().map { $0.step } == [0, 0, 0])
        await tearDown(harness)
    }

    @Test func nonRetryableRequestErrorIsImmediateFailureAndExplicitRetryRecovers() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        manager.setNextUploadRequestError(.permanent("no space left"))
        await #expect(throws: UploadCoordinatorError.failed("no space left")) {
            _ = try await coordinator.enqueue(
                conversationID: conversationID,
                stagingDir: try stagingDir(),
                aspectWidth: 720,
                aspectHeight: 1280
            )
        }
        let failed = try #require(await coordinator.pendingItems().first)
        #expect(failed.state == .failed)
        #expect(failed.lastError == "no space left")
        #expect(driver.startedSteps().isEmpty)

        await coordinator.retryUpload(failed.id)
        let retried = try #require(await coordinator.pendingItems().first)
        #expect(retried.state != .failed)
        #expect(driver.startedSteps().map { $0.step } == [0])
        await tearDown(harness)
    }

    @Test func staleTaskIdentifierForCurrentStepIsAcceptedOnceWithoutDuplicateNextTask() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        let uploadID = try await coordinator.enqueue(
            conversationID: conversationID,
            stagingDir: try stagingDir(),
            aspectWidth: 720,
            aspectHeight: 1280
        )
        let stale = driver.makeCompletion(
            uploadID: uploadID,
            step: 0,
            taskIdentifier: 9_999,
            statusCode: 200,
            body: "blob-receipt"
        )
        await coordinator.handleCompletion(stale)
        #expect(manager.completeCallSteps() == [0])
        #expect(driver.startedSteps().map { $0.step } == [0, 1])
        let active = driver.activeSnapshots()
        #expect(active.count == 1)
        #expect(active.first?.metadata.stepIndex == 1)
        let job = try #require(manager.job(uploadID))
        #expect(job.state != "done")
        #expect(job.completedSteps == 1)
        await tearDown(harness)
    }
    @Test func malformedUploadURLIsTerminalAndRetryClearsIt() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let driver = harness.driver
        let coordinator = harness.coordinator
        manager.setNextUploadURL("http://[")
        await #expect(throws: UploadCoordinatorError.failed("Invalid upload URL.")) {
            _ = try await coordinator.enqueue(
                conversationID: conversationID,
                stagingDir: try stagingDir(),
                aspectWidth: 720,
                aspectHeight: 1280
            )
        }
        let failed = try #require(await coordinator.pendingItems().first)
        #expect(failed.state == .failed)
        #expect(failed.lastError == "Invalid upload URL.")
        #expect(driver.startedSteps().isEmpty)
        await coordinator.retryUpload(failed.id)
        let retried = try #require(await coordinator.pendingItems().first)
        #expect(retried.state != .failed)
        #expect(driver.startedSteps().map { $0.step } == [0])
        await tearDown(harness)
    }

    @Test func terminalFailurePersistsAcrossCoordinatorRelaunchAndRequiresExplicitRetry() async throws {
        let harness = try makeHarness()
        let manager = harness.fakeManager
        let coordinator = harness.coordinator
        manager.setNextUploadRequestError(.permanent("no space left"))
        await #expect(throws: UploadCoordinatorError.failed("no space left")) {
            _ = try await coordinator.enqueue(
                conversationID: conversationID,
                stagingDir: try stagingDir(),
                aspectWidth: 720,
                aspectHeight: 1280
            )
        }
        let failed = try #require(await coordinator.pendingItems().first)
        #expect(failed.state == .failed)
        await coordinator.close()

        // A fresh coordinator over the same account cache directory simulates
        // process relaunch. It must not silently auto-retry the terminal job.
        let secondDriver = FakeUploadSessionDriver()
        let second = UploadCoordinator(
            coordinator: harness.coordinatorHandle,
            keyring: nil,
            cacheDir: harness.cacheDir,
            listener: harness.bridge,
            groupHost: nil,
            sessionIdentifier: "app.waffle.tests.upload.relaunch.\(UUID().uuidString)",
            registry: BackgroundUploadRegistry(),
            managerFactory: { _, _, _, _ in manager },
            sessionDriverFactory: { _, _, _ in secondDriver },
            classifier: Self.classifier,
            onJobsChanged: { _ in },
            onUploadCompleted: {},
            onReauthRequired: {}
        )
        await second.resumePendingUploads()
        let stillFailed = try #require(await second.pendingItems().first { $0.id == failed.id })
        #expect(stillFailed.state == .failed)
        #expect(secondDriver.startedSteps().isEmpty)

        await second.retryUpload(failed.id)
        let retried = try #require(await second.pendingItems().first { $0.id == failed.id })
        #expect(retried.state != .failed)
        #expect(secondDriver.startedSteps().map { $0.step } == [0])
        await second.close()
        await tearDown(harness)
    }
}
