import Foundation
import Synchronization
import WaffleCore

private let uploadCoreQueue = DispatchQueue(
    label: "app.waffle.upload-core",
    qos: .utility,
    attributes: .concurrent
)

private struct UploadBox<T>: @unchecked Sendable {
    let value: T
}

private func runUploadBlocking<T>(_ work: UploadBox<() throws -> T>) async throws -> T {
    let result: UploadBox<T> = try await withCheckedThrowingContinuation { continuation in
        uploadCoreQueue.async {
            continuation.resume(with: Result { UploadBox(value: try work.value()) })
        }
    }
    return result.value
}

/// Metadata stored in `URLSessionTask.taskDescription` so every upload task
/// carries both its upload job ID and exact step index across app relaunches.
struct UploadTaskMetadata: Equatable, Sendable {
    let uploadID: String
    let stepIndex: Int

    var encoded: String {
        "\(uploadID)|\(stepIndex)"
    }

    init(uploadID: String, stepIndex: Int) {
        self.uploadID = uploadID
        self.stepIndex = stepIndex
    }

    init?(encoded: String?) {
        guard let encoded, let sep = encoded.lastIndex(of: "|") else { return nil }
        let id = String(encoded[..<sep])
        let stepStr = String(encoded[encoded.index(after: sep)...])
        guard !id.isEmpty, let step = Int(stepStr), step >= 0 else { return nil }
        self.uploadID = id
        self.stepIndex = step
    }
}

/// One completed background `URLSessionUploadTask` event.
struct UploadTaskCompletion: Sendable {
    let metadata: UploadTaskMetadata
    let taskIdentifier: Int
    let statusCode: Int
    let body: Data
    let dpopNonce: String
    let transportErrorMessage: String?
    let wasCancelled: Bool
}

struct UploadActiveTask: Equatable, Sendable {
    let metadata: UploadTaskMetadata
    let taskIdentifier: Int
}

/// Process-wide registry that reconnects background `URLSession` instances at
/// launch (`application(_:handleEventsForBackgroundURLSession:completionHandler:)`),
/// buffers completions that arrive before `UploadCoordinator` attaches, and
/// invokes the system completion handler exactly once when
/// `urlSessionDidFinishEvents(forBackgroundURLSession:)` fires.
/// It also resolves orphan handlers when the account state is definitively
/// signed out so iOS is never left waiting for a handler that will never attach.
final class BackgroundUploadRegistry: Sendable {
    static let shared = BackgroundUploadRegistry()

    private struct Entry {
        var sessionToken: UUID = UUID()
        var session: URLSession?
        var delegate: UploadSessionDelegate?
        var completionHandler: (@Sendable () -> Void)?
        var didFinishSystemEvents = false
        var pendingEventsToProcess = 0
        var bufferedEvents: [UploadTaskCompletion] = []
        var consumer: (@Sendable (UploadTaskCompletion) -> Void)?
    }

    private struct State {
        var entries: [String: Entry] = [:]
        var authResolved = false
        var activeDID: String?
    }

    private let state = Mutex(State())

    static func sessionIdentifier(forDID did: String) -> String {
        "app.waffle.ios.uploads.\(AccountStorage.accountHash(forDID: did).prefix(16))"
    }

    /// Records the signed-in account (or nil when signed out) after the launch
    /// Keychain read. Orphan background sessions that can no longer belong to
    /// the active account have their completion handlers invoked immediately.
    func resolveActiveAccount(_ did: String?) {
        let expected = did.map { Self.sessionIdentifier(forDID: $0) }
        let removed: [Entry] = state.withLock { state in
            state.authResolved = true
            state.activeDID = did
            var removed: [Entry] = []
            let keys = state.entries.keys.filter { key in
                guard let expected else { return true }
                return key != expected
            }
            for key in keys {
                if let entry = state.entries.removeValue(forKey: key) {
                    removed.append(entry)
                }
            }
            return removed
        }
        for entry in removed {
            entry.session?.invalidateAndCancel()
            entry.completionHandler?()
        }
    }

    /// Called by `WaffleAppDelegate` at launch when iOS wakes the app for a
    /// background upload session. Reconnects the `URLSession` immediately so
    /// pending delegate callbacks can be delivered.
    func handleBackgroundEvents(identifier: String, completionHandler: @escaping () -> Void) {
        let boxed = UploadBox(value: completionHandler)
        let sendableHandler: @Sendable () -> Void = {
            DispatchQueue.main.async {
                boxed.value()
            }
        }
        let shouldResolveImmediately: Bool = state.withLock { state in
            if state.authResolved {
                guard let activeDID = state.activeDID else { return true }
                if identifier != Self.sessionIdentifier(forDID: activeDID) {
                    return true
                }
                // Active account already resolved: keep this event for its
                // coordinator to attach (post-launch background deliveries).
            }
            var entry = state.entries[identifier] ?? Entry()
            entry.completionHandler = sendableHandler
            entry.didFinishSystemEvents = false
            if entry.session == nil {
                let (session, delegate) = Self.makeBackgroundSession(
                    identifier: identifier,
                    sessionToken: entry.sessionToken,
                    registry: self
                )
                entry.session = session
                entry.delegate = delegate
            }
            state.entries[identifier] = entry
            return false
        }
        if shouldResolveImmediately {
            sendableHandler()
        }
    }

    /// Attaches an active `UploadCoordinator` consumer to `identifier`, returning
    /// the live `URLSession`, its `sessionToken`, and any events buffered before
    /// attachment.
    func attach(
        identifier: String,
        customConfiguration: URLSessionConfiguration?,
        consumer: @escaping @Sendable (UploadTaskCompletion) -> Void
    ) -> (session: URLSession, sessionToken: UUID, buffered: [UploadTaskCompletion]) {
        let result: (URLSession, UUID, [UploadTaskCompletion], (@Sendable () -> Void)?) = state.withLock { state in
            var entry = state.entries[identifier] ?? Entry()
            entry.consumer = consumer
            if entry.session == nil {
                if let customConfiguration {
                    let delegate = UploadSessionDelegate(
                        identifier: identifier,
                        sessionToken: entry.sessionToken,
                        registry: self
                    )
                    let session = URLSession(configuration: customConfiguration, delegate: delegate, delegateQueue: nil)
                    entry.session = session
                    entry.delegate = delegate
                } else {
                    let (session, delegate) = Self.makeBackgroundSession(
                        identifier: identifier,
                        sessionToken: entry.sessionToken,
                        registry: self
                    )
                    entry.session = session
                    entry.delegate = delegate
                }
            }
            let buffered = entry.bufferedEvents
            entry.bufferedEvents.removeAll()
            let readyHandler = Self.takeHandlerIfReady(&entry)
            state.entries[identifier] = entry
            return (entry.session!, entry.sessionToken, buffered, readyHandler)
        }
        result.3?()
        return (result.0, result.1, result.2)
    }

    /// Detaches the coordinator and invalidates the session on sign-out/close.
    /// Any late callbacks carrying the old `sessionToken` are ignored.
    func detachAndInvalidate(identifier: String) {
        let removed: Entry? = state.withLock { state in
            state.entries.removeValue(forKey: identifier)
        }
        removed?.session?.invalidateAndCancel()
        removed?.completionHandler?()
    }

    /// Invalidates any background-launched session entries that never received
    /// an active `UploadCoordinator` consumer (e.g., launch-time reauth or
    /// signed-out app launch), invoking their stored completion handlers so iOS
    /// is never hung waiting for completion.
    func detachAllOrphans() {
        let orphans: [Entry] = state.withLock { state in
            let orphanKeys = state.entries.compactMap { key, entry in
                entry.consumer == nil ? key : nil
            }
            return orphanKeys.compactMap { state.entries.removeValue(forKey: $0) }
        }
        for entry in orphans {
            entry.session?.invalidateAndCancel()
            entry.completionHandler?()
        }
    }

    /// Marks one delivered/buffered event as fully processed by `UploadCoordinator`,
    /// ignoring stale `sessionToken`s from previously closed coordinators.
    func markEventProcessed(for identifier: String, sessionToken: UUID) {
        let handler: (@Sendable () -> Void)? = state.withLock { state in
            guard var entry = state.entries[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.pendingEventsToProcess = max(0, entry.pendingEventsToProcess - 1)
            let ready = Self.takeHandlerIfReady(&entry)
            state.entries[identifier] = entry
            return ready
        }
        handler?()
    }

    func recordCompletion(_ event: UploadTaskCompletion, for identifier: String, sessionToken: UUID) {
        let consumer: (@Sendable (UploadTaskCompletion) -> Void)? = state.withLock { state in
            guard var entry = state.entries[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.pendingEventsToProcess += 1
            if let consumer = entry.consumer {
                state.entries[identifier] = entry
                return consumer
            }
            entry.bufferedEvents.append(event)
            state.entries[identifier] = entry
            return nil
        }
        consumer?(event)
    }

    func finishBackgroundEvents(for identifier: String, sessionToken: UUID) {
        let handler: (@Sendable () -> Void)? = state.withLock { state in
            guard var entry = state.entries[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.didFinishSystemEvents = true
            let ready = Self.takeHandlerIfReady(&entry)
            state.entries[identifier] = entry
            return ready
        }
        handler?()
    }

    /// Returns the active session token for `identifier` (for testing).
    func activeSessionToken(for identifier: String) -> UUID? {
        state.withLock { $0.entries[identifier]?.sessionToken }
    }

    /// Test/diagnostic view of whether a background event is waiting for attach.
    func hasPendingEntry(for identifier: String) -> Bool {
        state.withLock { $0.entries[identifier] != nil }
    }

    private static func takeHandlerIfReady(_ entry: inout Entry) -> (@Sendable () -> Void)? {
        guard entry.didFinishSystemEvents,
              entry.consumer != nil,
              entry.bufferedEvents.isEmpty,
              entry.pendingEventsToProcess == 0,
              let handler = entry.completionHandler else {
            return nil
        }
        entry.completionHandler = nil
        entry.didFinishSystemEvents = false
        return handler
    }

    private static func makeBackgroundSession(
        identifier: String,
        sessionToken: UUID,
        registry: BackgroundUploadRegistry
    ) -> (URLSession, UploadSessionDelegate) {
        let config = URLSessionConfiguration.background(withIdentifier: identifier)
        config.sessionSendsLaunchEvents = true
        config.isDiscretionary = false
        config.waitsForConnectivity = true
        let delegate = UploadSessionDelegate(identifier: identifier, sessionToken: sessionToken, registry: registry)
        let session = URLSession(configuration: config, delegate: delegate, delegateQueue: nil)
        return (session, delegate)
    }
}

/// Immediate send failure reported when a queued job reaches a terminal state
/// during preparation/request creation.
enum UploadCoordinatorError: Error, LocalizedError, Equatable, Sendable {
    case failed(String)

    var errorDescription: String? {
        switch self {
        case .failed(let message): message
        }
    }
}

/// Plain values crossing from the Go upload manager adapter into the actor.
struct UploadJobSnapshot: Equatable, Sendable {
    let id: String
    let conversationID: String
    let state: String
    let completedSteps: Int
    let totalSteps: Int
    let createdAtMs: Int64
    let lastError: String
}

struct UploadRequestSpec: Sendable {
    let method: String
    let url: String
    let contentType: String
    let authorization: String
    let dPoP: String
    let bodyPath: String
    let bodyBytes: Data?
    let stepIndex: Int
    let totalSteps: Int
}

/// Thin testable seam over `MobileUploadManager` so coordinator state-machine
/// tests can use controllable fakes without a network or Go runtime state.
protocol UploadManaging: Sendable {
    func attachKeyring(_ keyring: MobileKeyring)
    func setGroupHost(_ host: String?) throws
    func prepareSend(
        conversationID: String,
        stagingDir: String,
        aspectWidth: Int64,
        aspectHeight: Int64,
        metadataJSON: Data?
    ) throws -> String
    func uploadRequest(_ uploadID: String) throws -> UploadRequestSpec
    func completeUploadStep(
        uploadID: String,
        stepIndex: Int,
        status: Int,
        body: Data,
        dpopNonce: String
    ) throws -> Bool
    func retryUpload(_ uploadID: String) throws
    func pendingUploads() -> [UploadJobSnapshot]
    func cancelUpload(_ uploadID: String) throws
    func close()
}

final class CoreUploadManagerAdapter: UploadManaging, @unchecked Sendable {
    private let raw: MobileUploadManager

    init(raw: MobileUploadManager) {
        self.raw = raw
    }

    func attachKeyring(_ keyring: MobileKeyring) {
        raw.attach(keyring)
    }

    func setGroupHost(_ host: String?) throws {
        try raw.setGroupHost(host ?? "")
    }

    func prepareSend(
        conversationID: String,
        stagingDir: String,
        aspectWidth: Int64,
        aspectHeight: Int64,
        metadataJSON: Data?
    ) throws -> String {
        var error: NSError?
        let id = raw.prepareSend(
            conversationID,
            stagingDir: stagingDir,
            aspectW: aspectWidth,
            aspectH: aspectHeight,
            metadataJSON: metadataJSON,
            error: &error
        )
        if let error {
            throw error
        }
        guard !id.isEmpty else {
            throw CoreError.unavailable("upload preparation")
        }
        return id
    }

    func uploadRequest(_ uploadID: String) throws -> UploadRequestSpec {
        let request = try raw.uploadRequest(uploadID)
        return UploadRequestSpec(
            method: request.method,
            url: request.url,
            contentType: request.contentType,
            authorization: request.authorization,
            dPoP: request.dPoP,
            bodyPath: request.bodyPath,
            bodyBytes: request.bodyBytes,
            stepIndex: Int(request.stepIndex),
            totalSteps: Int(request.totalSteps)
        )
    }

    func completeUploadStep(
        uploadID: String,
        stepIndex: Int,
        status: Int,
        body: Data,
        dpopNonce: String
    ) throws -> Bool {
        var finished = ObjCBool(false)
        try raw.completeUploadStep(
            uploadID,
            step: stepIndex,
            status: status,
            body: body,
            dpopNonce: dpopNonce,
            ret0_: &finished
        )
        return finished.boolValue
    }

    func retryUpload(_ uploadID: String) throws {
        try raw.retryUpload(uploadID)
    }

    func pendingUploads() -> [UploadJobSnapshot] {
        guard let list = raw.pendingUploads() else { return [] }
        return (0..<list.len()).compactMap { index in
            guard let job = list.get(index) else { return nil }
            return UploadJobSnapshot(
                id: job.id_,
                conversationID: job.conversationID,
                state: job.state,
                completedSteps: Int(job.completedSteps),
                totalSteps: Int(job.totalSteps),
                createdAtMs: job.createdAtMs,
                lastError: job.lastError
            )
        }
    }

    func cancelUpload(_ uploadID: String) throws {
        try raw.cancelUpload(uploadID)
    }

    func close() {
        raw.close()
    }
}

enum CoreUploadManagerFactory {
    static func make(
        coordinator: CoordinatorHandle,
        cacheDir: URL,
        listener: CoreListenerBridge,
        groupHost: String?
    ) throws -> any UploadManaging {
        var error: NSError?
        guard let raw = MobileNewUploadManagerWithCoordinator(
            coordinator.raw,
            cacheDir.path(percentEncoded: false),
            listener,
            &error
        ) else {
            throw error ?? CoreError.unavailable("the upload manager")
        }
        let adapter = CoreUploadManagerAdapter(raw: raw)
        do {
            try adapter.setGroupHost(groupHost)
        } catch {
            raw.close()
            throw error
        }
        return adapter
    }
}

struct UploadURLRequest: Sendable {
    let url: URL
    let method: String
    let headers: [String: String]
    let bodyFile: URL
    let metadata: UploadTaskMetadata
}

/// Testable seam over the background `URLSession`/registry so coordinator
/// interleavings can be driven deterministically.
protocol UploadSessionDriving: Sendable {
    func attach(consumer: @escaping @Sendable (UploadTaskCompletion) -> Void) async -> [UploadTaskCompletion]
    func acknowledge(_ event: UploadTaskCompletion) async
    func activeTasks() async -> [UploadActiveTask]
    func startTask(_ request: UploadURLRequest) async throws -> Int
    func cancel(uploadID: String) async
    func detach() async
}

actor LiveUploadSessionDriver: UploadSessionDriving {
    private let identifier: String
    private let customConfiguration: URLSessionConfiguration?
    private let registry: BackgroundUploadRegistry
    private var urlSession: URLSession?
    private var sessionToken: UUID?

    init(
        identifier: String,
        customConfiguration: URLSessionConfiguration?,
        registry: BackgroundUploadRegistry
    ) {
        self.identifier = identifier
        self.customConfiguration = customConfiguration
        self.registry = registry
    }

    func attach(consumer: @escaping @Sendable (UploadTaskCompletion) -> Void) async -> [UploadTaskCompletion] {
        let attached = registry.attach(
            identifier: identifier,
            customConfiguration: customConfiguration,
            consumer: consumer
        )
        urlSession = attached.session
        sessionToken = attached.sessionToken
        return attached.buffered
    }

    func acknowledge(_ event: UploadTaskCompletion) async {
        guard let token = sessionToken else { return }
        registry.markEventProcessed(for: identifier, sessionToken: token)
    }

    func activeTasks() async -> [UploadActiveTask] {
        guard let urlSession else { return [] }
        let tasks = await urlSession.allTasks
        return tasks.compactMap { task in
            guard task.state == .running || task.state == .suspended,
                  let metadata = UploadTaskMetadata(encoded: task.taskDescription) else {
                return nil
            }
            return UploadActiveTask(metadata: metadata, taskIdentifier: task.taskIdentifier)
        }
    }

    func startTask(_ request: UploadURLRequest) async throws -> Int {
        guard let urlSession else {
            throw CoreError.unavailable("the background upload session")
        }
        var urlRequest = URLRequest(url: request.url)
        urlRequest.httpMethod = request.method
        for (field, value) in request.headers {
            urlRequest.setValue(value, forHTTPHeaderField: field)
        }
        let task = urlSession.uploadTask(with: urlRequest, fromFile: request.bodyFile)
        task.taskDescription = request.metadata.encoded
        task.resume()
        return task.taskIdentifier
    }

    func cancel(uploadID: String) async {
        guard let urlSession else { return }
        let tasks = await urlSession.allTasks
        for task in tasks {
            if let metadata = UploadTaskMetadata(encoded: task.taskDescription), metadata.uploadID == uploadID {
                task.cancel()
            }
        }
    }

    func detach() async {
        registry.detachAndInvalidate(identifier: identifier)
        urlSession = nil
        sessionToken = nil
    }
}

/// Drives the shared `SessionCoordinator`'s `UploadManager` with a native
/// background `URLSession`, streaming sealed ciphertext files from disk and
/// reporting the explicit step index for every `URLSession` completion.
actor UploadCoordinator {
    typealias ManagerFactory = @Sendable (
        CoordinatorHandle,
        URL,
        CoreListenerBridge,
        String?
    ) throws -> any UploadManaging
    typealias SessionDriverFactory = @Sendable (String, URLSessionConfiguration?, BackgroundUploadRegistry) -> any UploadSessionDriving

    private static let terminalFailuresFileName = "upload-terminal-failures.json"

    private enum CompletionAction {
        case none
        case drive(String)
        case retry(String, immediate: Bool)
        case reauth
        case completed(String)
    }

    private let coordinator: CoordinatorHandle
    private var keyring: KeyringHandle?
    private let cacheDir: URL
    private let listener: CoreListenerBridge
    private let groupHost: String?
    private let sessionIdentifier: String
    private let registry: BackgroundUploadRegistry
    private let driver: any UploadSessionDriving
    private let managerFactory: ManagerFactory
    private let classifier: CoreErrorClassifier
    private let onJobsChanged: @Sendable ([UploadItem]) -> Void
    private let onUploadCompleted: @Sendable () -> Void
    private let onReauthRequired: @Sendable () -> Void

    private var manager: (any UploadManaging)?
    /// Retained after close so a send that lost its account race can still
    /// cancel its queued job before cache/state teardown completes.
    private var retiredManager: (any UploadManaging)?
    private var isAttached = false
    /// Slot value `-1` reserves an in-progress operation; a non-negative value
    /// is the exact step index of the active `URLSession` task.
    private var inFlightSteps: [String: Int] = [:]
    private var activeTaskIDs: [String: Int] = [:]
    private var finishedUploadIDs: Set<String> = []
    /// Synchronous cancel fence: set BEFORE any await in `cancelUpload`.
    private var cancelledUploadIDs: Set<String> = []
    private var localErrors: [String: String] = [:]
    private var retryTasks: [String: Task<Void, Never>] = [:]
    private var retryAttempts: [String: Int] = [:]
    /// Locally terminal jobs (retry exhaustion or non-retryable request errors)
    /// are surfaced as failed so the UI never claims nothing is happening while
    /// showing pending/uploading progress. Explicit Retry clears this state.
    private var terminalFailedUploadIDs: Set<String> = []
    private let maxRetryAttempts: Int
    private let retryDelayProvider: @Sendable (_ attempt: Int, _ immediate: Bool) -> TimeInterval

    /// Per-upload FIFO gate: completion processing and transfer driving never
    /// interleave for the same upload even across actor awaits.
    private var busyUploads: Set<String> = []
    private var uploadWaiters: [String: [CheckedContinuation<Void, Never>]] = [:]
    private var pendingBuffered: [UploadTaskCompletion] = []
    private var isDrainingBuffered = false
    private var drainWaiters: [CheckedContinuation<Void, Never>] = []
    private var deferredDrives: [String] = []

    private var activeEnqueueCount = 0
    private var enqueueDrainWaiters: [CheckedContinuation<Void, Never>] = []
    private var isClosed = false
    private var isClosing = false
    private var closeWaiters: [CheckedContinuation<Void, Never>] = []

    init(
        coordinator: CoordinatorHandle,
        keyring: KeyringHandle?,
        cacheDir: URL,
        listener: CoreListenerBridge,
        groupHost: String? = nil,
        sessionIdentifier: String? = nil,
        sessionConfiguration: URLSessionConfiguration? = nil,
        registry: BackgroundUploadRegistry = .shared,
        managerFactory: @escaping ManagerFactory = CoreUploadManagerFactory.make,
        sessionDriverFactory: @escaping SessionDriverFactory = { identifier, configuration, registry in
            LiveUploadSessionDriver(
                identifier: identifier,
                customConfiguration: configuration,
                registry: registry
            )
        },
        classifier: CoreErrorClassifier = .live,
        maxRetryAttempts: Int = 6,
        retryDelayProvider: @escaping @Sendable (_ attempt: Int, _ immediate: Bool) -> TimeInterval = { attempt, immediate in
            immediate && attempt <= 2
                ? 0.25
                : min(30.0, pow(2.0, Double(attempt - 1)))
        },
        onJobsChanged: @escaping @Sendable ([UploadItem]) -> Void,
        onUploadCompleted: @escaping @Sendable () -> Void,
        onReauthRequired: @escaping @Sendable () -> Void
    ) {
        self.coordinator = coordinator
        self.keyring = keyring
        self.cacheDir = cacheDir
        self.listener = listener
        self.groupHost = groupHost
        self.sessionIdentifier = sessionIdentifier
            ?? BackgroundUploadRegistry.sessionIdentifier(forDID: coordinator.currentSession()?.did ?? "")
        self.registry = registry
        self.managerFactory = managerFactory
        self.classifier = classifier
        self.maxRetryAttempts = max(1, maxRetryAttempts)
        self.retryDelayProvider = retryDelayProvider
        self.onJobsChanged = onJobsChanged
        self.onUploadCompleted = onUploadCompleted
        self.onReauthRequired = onReauthRequired
        self.driver = sessionDriverFactory(
            self.sessionIdentifier,
            sessionConfiguration,
            registry
        )
        let persisted = Self.loadTerminalFailures(cacheDir: cacheDir)
        self.terminalFailedUploadIDs = Set(persisted.keys)
        self.localErrors = persisted
    }

    /// Initializes `MobileUploadManager`, attaches to the background `URLSession`,
    /// reconciles restored tasks, replays buffered launch events, and resumes
    /// remaining queued jobs without issuing duplicates.
    func start() async {
        guard !isClosed else { return }
        do {
            _ = try await ensureManager()
            guard !isClosed else { return }
            await attachAndDrain()
            guard !isClosed else { return }
            await reconcileInFlightTasks()
            await drainBufferedCompletions()
            publishPending()
            await resumePendingUploads()
        } catch {
            if !isClosed, classifier.isReauthRequired(error) {
                onReauthRequired()
            } else if !isClosed {
                print("waffle: upload manager init failed: \(error)")
            }
        }
    }

    func updateKeyring(_ updated: KeyringHandle) {
        guard !isClosed else { return }
        keyring = updated
        manager?.attachKeyring(updated.raw)
    }

    /// Stops accepting work, waits for any in-flight `enqueue` to cancel its
    /// queued job, then detaches the background session and closes the manager.
    func close() async {
        if isClosed {
            if isClosing {
                await withCheckedContinuation { continuation in
                    closeWaiters.append(continuation)
                }
            }
            return
        }
        isClosed = true
        isClosing = true
        for task in retryTasks.values {
            task.cancel()
        }
        retryTasks.removeAll()
        retryAttempts.removeAll()
        deferredDrives.removeAll()

        while activeEnqueueCount > 0 {
            await withCheckedContinuation { continuation in
                enqueueDrainWaiters.append(continuation)
            }
        }

        await driver.detach()
        let current = manager
        manager = nil
        retiredManager = current
        current?.close()
        isClosing = false
        let waiters = closeWaiters
        closeWaiters.removeAll()
        for waiter in waiters { waiter.resume() }
    }

    /// Prepares sealed blobs for `stagingDir`, persists the queue entry, and
    /// starts background transfer of step 0. A close/account switch during
    /// preparation cancels the prepared job before `close()` finishes.
    func enqueue(
        conversationID: String,
        stagingDir: URL,
        aspectWidth: Int64,
        aspectHeight: Int64,
        metadataJSON: Data? = nil
    ) async throws -> String {
        guard !isClosed else { throw CancellationError() }
        activeEnqueueCount += 1
        defer { finishEnqueue() }

        let manager = try await ensureManager()
        guard !isClosed else { throw CancellationError() }
        await attachAndDrain()
        guard !isClosed else { throw CancellationError() }

        let stagingPath = stagingDir.path(percentEncoded: false)
        let uploadID = try await runUploadBlocking(UploadBox {
            try manager.prepareSend(
                conversationID: conversationID,
                stagingDir: stagingPath,
                aspectWidth: aspectWidth,
                aspectHeight: aspectHeight,
                metadataJSON: metadataJSON
            )
        })

        if isClosed {
            try? await runUploadBlocking(UploadBox {
                try manager.cancelUpload(uploadID)
            })
            throw CancellationError()
        }

        cancelledUploadIDs.remove(uploadID)
        finishedUploadIDs.remove(uploadID)
        terminalFailedUploadIDs.remove(uploadID)
        localErrors.removeValue(forKey: uploadID)
        retryAttempts[uploadID] = 0
        publishPending()
        await driveNextStep(uploadID: uploadID)
        if isClosed {
            try? await runUploadBlocking(UploadBox {
                try manager.cancelUpload(uploadID)
            })
            throw CancellationError()
        }
        if terminalFailedUploadIDs.contains(uploadID) {
            throw UploadCoordinatorError.failed(
                localErrors[uploadID].flatMap { $0.isEmpty ? nil : $0 } ?? "Upload failed."
            )
        }
        return uploadID
    }

    func pendingItems() -> [UploadItem] {
        guard let manager else { return [] }
        return mapJobs(manager.pendingUploads())
    }

    /// Reconciles active `URLSession` tasks and resumes every non-failed,
    /// non-cancelled pending upload job not already in flight.
    func resumePendingUploads() async {
        guard !isClosed else { return }
        _ = try? await ensureManager()
        guard !isClosed else { return }
        await attachAndDrain()
        guard !isClosed else { return }
        await reconcileInFlightTasks()
        await drainBufferedCompletions()
        let items = pendingItems()
        for item in items where item.state != .failed && item.state != .done {
            guard !isClosed else { return }
            await driveNextStep(uploadID: item.id)
        }
    }

    /// Explicitly retries a pending/stalled or permanently failed upload job,
    /// resetting the persisted failed state through `UploadManager.RetryUpload`.
    func retryUpload(_ uploadID: String) async {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
        let manager: any UploadManaging
        do {
            manager = try await ensureManager()
        } catch {
            guard !isClosed else { return }
            if classifier.isReauthRequired(error) {
                onReauthRequired()
            } else {
                markTerminalFailure(uploadID, message: error.localizedDescription)
            }
            return
        }
        do {
            try await runUploadBlocking(UploadBox {
                try manager.retryUpload(uploadID)
            })
        } catch {
            guard !isClosed else { return }
            if classifier.isReauthRequired(error) {
                onReauthRequired()
            } else {
                markTerminalFailure(uploadID, message: error.localizedDescription)
            }
            return
        }
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts[uploadID] = 0
        let hadTerminal = terminalFailedUploadIDs.remove(uploadID) != nil
        localErrors.removeValue(forKey: uploadID)
        finishedUploadIDs.remove(uploadID)
        if hadTerminal { persistTerminalFailures() }
        publishPending()
        await driveNextStep(uploadID: uploadID)
    }

    /// Marks `uploadID` cancelled synchronously BEFORE any await so no in-flight
    /// completion or retry can advance or publish it while tasks are torn down.
    func cancelUpload(_ uploadID: String) async {
        cancelledUploadIDs.insert(uploadID)
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts.removeValue(forKey: uploadID)
        let hadTerminal = terminalFailedUploadIDs.remove(uploadID) != nil
        inFlightSteps.removeValue(forKey: uploadID)
        activeTaskIDs.removeValue(forKey: uploadID)
        localErrors.removeValue(forKey: uploadID)
        if hadTerminal { persistTerminalFailures() }
        publishPending()

        await driver.cancel(uploadID: uploadID)
        if let target = manager ?? retiredManager {
            try? await runUploadBlocking(UploadBox {
                try target.cancelUpload(uploadID)
            })
        }
        removeRecordBodyFile(for: uploadID)
        publishPending()
    }

    // MARK: - Completion processing

    func handleCompletion(_ event: UploadTaskCompletion) async {
        let action = await processCompletion(event)
        await dispatch(action)
        await driver.acknowledge(event)
    }

    private func dispatch(_ action: CompletionAction) async {
        switch action {
        case .none:
            break
        case .drive(let uploadID):
            if isDrainingBuffered {
                deferredDrives.append(uploadID)
            } else {
                await driveNextStep(uploadID: uploadID)
            }
        case let .retry(uploadID, immediate):
            scheduleRetry(uploadID: uploadID, immediate: immediate)
        case .reauth:
            onReauthRequired()
        case .completed(let uploadID):
            onUploadCompleted()
            _ = uploadID
        }
    }

    private func processCompletion(_ event: UploadTaskCompletion) async -> CompletionAction {
        let uploadID = event.metadata.uploadID
        let eventStep = event.metadata.stepIndex

        await acquireUploadLock(uploadID)
        defer { releaseUploadLock(uploadID) }

        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else {
            if activeTaskIDs[uploadID] == event.taskIdentifier || inFlightSteps[uploadID] == eventStep {
                inFlightSteps.removeValue(forKey: uploadID)
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            return .none
        }
        if finishedUploadIDs.contains(uploadID) {
            return .none
        }

        let manager: any UploadManaging
        do {
            manager = try await ensureManager()
        } catch {
            if isClosed { return .none }
            if activeTaskIDs[uploadID] == nil || activeTaskIDs[uploadID] == event.taskIdentifier
                || inFlightSteps[uploadID] == eventStep {
                inFlightSteps.removeValue(forKey: uploadID)
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            if classifier.isReauthRequired(error) { return .reauth }
            if classifier.isUploadRetryable(error) {
                localErrors[uploadID] = error.localizedDescription
                publishPending()
                return .retry(uploadID, immediate: false)
            }
            markTerminalFailure(uploadID, message: error.localizedDescription)
            return .none
        }

        guard let preJob = manager.pendingUploads().first(where: { $0.id == uploadID }) else {
            if activeTaskIDs[uploadID] == event.taskIdentifier || inFlightSteps[uploadID] == eventStep {
                inFlightSteps.removeValue(forKey: uploadID)
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            return .none
        }
        if preJob.state == UploadItem.State.failed.rawValue {
            if activeTaskIDs[uploadID] == event.taskIdentifier || inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            publishPending()
            return .none
        }

        let activeTaskID = activeTaskIDs[uploadID]
        let taskMatches = activeTaskID == nil || activeTaskID == event.taskIdentifier
        let isCurrentStep = preJob.completedSteps == eventStep
        let didReserve = taskMatches && isCurrentStep
        if didReserve {
            inFlightSteps[uploadID] = -1
        }

        let effectiveStatus = event.transportErrorMessage != nil ? 0 : event.statusCode
        var done = false
        var coreError: Error?
        do {
            done = try await runUploadBlocking(UploadBox {
                try manager.completeUploadStep(
                    uploadID: uploadID,
                    stepIndex: eventStep,
                    status: effectiveStatus,
                    body: event.body,
                    dpopNonce: event.dpopNonce
                )
            })
        } catch {
            coreError = error
        }

        if isClosed || cancelledUploadIDs.contains(uploadID) {
            if didReserve, inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            if activeTaskIDs[uploadID] == event.taskIdentifier || inFlightSteps[uploadID] == nil {
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            return .none
        }

        if let coreError {
            // A stale duplicate/out-of-order response never mutates the current
            // slot or fails the job; core already rejected it without advancing.
            guard isCurrentStep, taskMatches else {
                return .none
            }
            if didReserve, inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            activeTaskIDs.removeValue(forKey: uploadID)
            if isClosed { return .none }
            if classifier.isReauthRequired(coreError) {
                return .reauth
            }
            if classifier.isUploadRetryable(coreError) {
                localErrors[uploadID] = event.transportErrorMessage ?? coreError.localizedDescription
                publishPending()
                let nonceChallenge = !event.dpopNonce.isEmpty
                    && (effectiveStatus == 400 || effectiveStatus == 401)
                return .retry(uploadID, immediate: nonceChallenge)
            }
            markTerminalFailure(uploadID, message: coreError.localizedDescription)
            return .none
        }

        guard isCurrentStep else {
            return .none
        }

        let postJob = manager.pendingUploads().first(where: { $0.id == uploadID })
        let advanced = done || ((postJob?.completedSteps ?? preJob.completedSteps) > preJob.completedSteps)
        guard advanced else {
            if didReserve, inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            if taskMatches {
                activeTaskIDs.removeValue(forKey: uploadID)
            }
            localErrors[uploadID] = "Upload did not advance."
            publishPending()
            return .retry(uploadID, immediate: false)
        }

        // Accepting the first valid response for the step retires any other
        // duplicate task for this same upload before driving the next step.
        inFlightSteps.removeValue(forKey: uploadID)
        activeTaskIDs.removeValue(forKey: uploadID)
        await driver.cancel(uploadID: uploadID)
        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return .none }

        retryAttempts[uploadID] = 0
        localErrors.removeValue(forKey: uploadID)
        if done {
            finishedUploadIDs.insert(uploadID)
            retryTasks[uploadID]?.cancel()
            retryTasks.removeValue(forKey: uploadID)
            retryAttempts.removeValue(forKey: uploadID)
            removeRecordBodyFile(for: uploadID)
            publishPending()
            return .completed(uploadID)
        }
        publishPending()
        return .drive(uploadID)
    }

    // MARK: - Transfer driver

    private func reconcileInFlightTasks() async {
        let tasks = await driver.activeTasks()
        // Preserve in-progress local reservations (-1) and their associated task
        // identity while merging active URLSession tasks.
        var activeSteps = inFlightSteps.filter { $0.value == -1 }
        var activeIDs: [String: Int] = [:]
        for (uploadID, _) in activeSteps {
            if let taskID = activeTaskIDs[uploadID] {
                activeIDs[uploadID] = taskID
            }
        }
        for task in tasks {
            let uploadID = task.metadata.uploadID
            if cancelledUploadIDs.contains(uploadID) {
                await driver.cancel(uploadID: uploadID)
                continue
            }
            if activeSteps[uploadID] == -1 {
                // Never overwrite a completion/drive reservation with the
                // still-listed task that is currently being completed.
                continue
            }
            activeSteps[uploadID] = task.metadata.stepIndex
            activeIDs[uploadID] = task.taskIdentifier
        }
        inFlightSteps = activeSteps
        activeTaskIDs = activeIDs
    }

    private func driveNextStep(uploadID: String) async {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID),
              !terminalFailedUploadIDs.contains(uploadID) else { return }
        await acquireUploadLock(uploadID)
        defer { releaseUploadLock(uploadID) }
        guard !isClosed, !cancelledUploadIDs.contains(uploadID),
              !terminalFailedUploadIDs.contains(uploadID) else { return }
        guard inFlightSteps[uploadID] == nil else { return }

        let manager: any UploadManaging
        do {
            manager = try await ensureManager()
        } catch {
            guard !isClosed else { return }
            if classifier.isReauthRequired(error) {
                onReauthRequired()
                return
            }
            if classifier.isUploadRetryable(error) {
                localErrors[uploadID] = error.localizedDescription
                publishPending()
                scheduleRetry(uploadID: uploadID, immediate: false)
            } else {
                markTerminalFailure(uploadID, message: error.localizedDescription)
            }
            return
        }

        guard let currentJob = manager.pendingUploads().first(where: { $0.id == uploadID }),
              currentJob.state != UploadItem.State.done.rawValue,
              currentJob.state != UploadItem.State.failed.rawValue else {
            return
        }

        // Reserve the slot before any await so concurrent drives cannot duplicate.
        inFlightSteps[uploadID] = -1
        do {
            let requestSpec = try await runUploadBlocking(UploadBox {
                try manager.uploadRequest(uploadID)
            })
            guard !isClosed, !cancelledUploadIDs.contains(uploadID) else {
                inFlightSteps.removeValue(forKey: uploadID)
                return
            }
            guard let url = URL(string: requestSpec.url) else {
                markTerminalFailure(uploadID, message: "Invalid upload URL.")
                return
            }
            var headers: [String: String] = [:]
            if !requestSpec.contentType.isEmpty {
                headers["Content-Type"] = requestSpec.contentType
            }
            if !requestSpec.authorization.isEmpty {
                headers["Authorization"] = requestSpec.authorization
            }
            if !requestSpec.dPoP.isEmpty {
                headers["DPoP"] = requestSpec.dPoP
            }
            let bodyFile: URL
            if !requestSpec.bodyPath.isEmpty {
                bodyFile = URL(filePath: requestSpec.bodyPath)
            } else {
                let recordFile = recordBodyFileURL(for: uploadID)
                try FileManager.default.createDirectory(
                    at: recordFile.deletingLastPathComponent(),
                    withIntermediateDirectories: true
                )
                try (requestSpec.bodyBytes ?? Data()).write(to: recordFile, options: .atomic)
                bodyFile = recordFile
            }
            guard !isClosed, !cancelledUploadIDs.contains(uploadID) else {
                inFlightSteps.removeValue(forKey: uploadID)
                return
            }
            let metadata = UploadTaskMetadata(uploadID: uploadID, stepIndex: requestSpec.stepIndex)
            let request = UploadURLRequest(
                url: url,
                method: requestSpec.method.isEmpty ? "POST" : requestSpec.method,
                headers: headers,
                bodyFile: bodyFile,
                metadata: metadata
            )
            let taskIdentifier = try await driver.startTask(request)
            if isClosed || cancelledUploadIDs.contains(uploadID) {
                await driver.cancel(uploadID: uploadID)
                inFlightSteps.removeValue(forKey: uploadID)
                return
            }
            activeTaskIDs[uploadID] = taskIdentifier
            inFlightSteps[uploadID] = metadata.stepIndex
            publishPending()
        } catch {
            if inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            activeTaskIDs.removeValue(forKey: uploadID)
            if isClosed || error is CancellationError { return }
            if classifier.isReauthRequired(error) {
                onReauthRequired()
                return
            }
            if classifier.isUploadRetryable(error) {
                localErrors[uploadID] = error.localizedDescription
                publishPending()
                scheduleRetry(uploadID: uploadID, immediate: false)
            } else {
                markTerminalFailure(uploadID, message: error.localizedDescription)
            }
        }
    }

    private func scheduleRetry(uploadID: String, immediate: Bool) {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID),
              !terminalFailedUploadIDs.contains(uploadID) else { return }
        let attempt = (retryAttempts[uploadID] ?? 0) + 1
        retryAttempts[uploadID] = attempt
        guard attempt <= maxRetryAttempts else {
            let message = localErrors[uploadID].flatMap { $0.isEmpty ? nil : $0 }
                ?? "Upload failed after repeated attempts."
            markTerminalFailure(uploadID, message: message)
            return
        }

        let delaySeconds = max(0, retryDelayProvider(attempt, immediate))
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delaySeconds))
            guard !Task.isCancelled else { return }
            await self?.driveNextStep(uploadID: uploadID)
        }
    }

    private func markTerminalFailure(_ uploadID: String, message: String) {
        terminalFailedUploadIDs.insert(uploadID)
        localErrors[uploadID] = message
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts.removeValue(forKey: uploadID)
        inFlightSteps.removeValue(forKey: uploadID)
        activeTaskIDs.removeValue(forKey: uploadID)
        persistTerminalFailures()
        publishPending()
    }

    private static func terminalFailuresURL(cacheDir: URL) -> URL {
        cacheDir.appending(path: terminalFailuresFileName)
    }

    private static func loadTerminalFailures(cacheDir: URL) -> [String: String] {
        guard let data = try? Data(contentsOf: terminalFailuresURL(cacheDir: cacheDir)),
              let decoded = try? JSONDecoder().decode([String: String].self, from: data) else {
            return [:]
        }
        return decoded
    }

    private func persistTerminalFailures() {
        let url = Self.terminalFailuresURL(cacheDir: cacheDir)
        guard !terminalFailedUploadIDs.isEmpty else {
            try? FileManager.default.removeItem(at: url)
            return
        }
        var persisted: [String: String] = [:]
        for uploadID in terminalFailedUploadIDs {
            persisted[uploadID] = localErrors[uploadID].flatMap { $0.isEmpty ? nil : $0 } ?? "Upload failed."
        }
        guard let data = try? JSONEncoder().encode(persisted) else { return }
        try? FileManager.default.createDirectory(at: cacheDir, withIntermediateDirectories: true)
        try? data.write(to: url, options: .atomic)
    }

    // MARK: - Session/registry attachment

    private func attachAndDrain() async {
        await attachSession()
        await drainBufferedCompletions()
    }

    private func attachSession() async {
        if isAttached { return }
        isAttached = true
        let buffered = await driver.attach { [weak self] event in
            Task { [weak self] in
                await self?.handleCompletion(event)
            }
        }
        pendingBuffered.append(contentsOf: buffered)
    }

    private func drainBufferedCompletions() async {
        if isDrainingBuffered {
            await withCheckedContinuation { continuation in
                drainWaiters.append(continuation)
            }
            return
        }
        guard !pendingBuffered.isEmpty else { return }
        isDrainingBuffered = true
        defer {
            isDrainingBuffered = false
            let waiters = drainWaiters
            drainWaiters.removeAll()
            for waiter in waiters { waiter.resume() }
        }
        while !pendingBuffered.isEmpty {
            if isClosed {
                pendingBuffered.removeAll()
                break
            }
            let event = pendingBuffered.removeFirst()
            await handleCompletion(event)
        }
        while !deferredDrives.isEmpty, !isClosed {
            let uploadID = deferredDrives.removeFirst()
            await driveNextStep(uploadID: uploadID)
        }
    }

    // MARK: - Per-upload gate

    private func acquireUploadLock(_ uploadID: String) async {
        if !busyUploads.contains(uploadID) {
            busyUploads.insert(uploadID)
            return
        }
        await withCheckedContinuation { continuation in
            uploadWaiters[uploadID, default: []].append(continuation)
        }
    }

    private func releaseUploadLock(_ uploadID: String) {
        if var waiters = uploadWaiters[uploadID], !waiters.isEmpty {
            let next = waiters.removeFirst()
            uploadWaiters[uploadID] = waiters
            next.resume()
        } else {
            busyUploads.remove(uploadID)
        }
    }

    private func finishEnqueue() {
        activeEnqueueCount = max(0, activeEnqueueCount - 1)
        guard activeEnqueueCount == 0 else { return }
        let waiters = enqueueDrainWaiters
        enqueueDrainWaiters.removeAll()
        for waiter in waiters { waiter.resume() }
    }

    // MARK: - Helpers

    private func ensureManager() async throws -> any UploadManaging {
        if let manager {
            return manager
        }
        await CoreSetup.ready()
        guard !isClosed else { throw CancellationError() }
        if let manager {
            return manager
        }
        try AccountStorage.ensureDirectory(cacheDir)
        let coordinator = self.coordinator
        let cacheDir = self.cacheDir
        let listener = self.listener
        let groupHost = self.groupHost
        let factory = self.managerFactory
        let created = try await runUploadBlocking(UploadBox {
            try factory(coordinator, cacheDir, listener, groupHost)
        })
        if isClosed {
            created.close()
            throw CancellationError()
        }
        if let keyring {
            created.attachKeyring(keyring.raw)
        }
        manager = created
        return created
    }

    private func mapJobs(_ jobs: [UploadJobSnapshot]) -> [UploadItem] {
        jobs.compactMap { raw in
            guard !cancelledUploadIDs.contains(raw.id) else { return nil }
            let terminal = terminalFailedUploadIDs.contains(raw.id)
            let mergedError: String
            if terminal {
                mergedError = localErrors[raw.id].flatMap { $0.isEmpty ? nil : $0 }
                    ?? (raw.lastError.isEmpty ? "Upload failed." : raw.lastError)
            } else {
                mergedError = raw.lastError.isEmpty ? (localErrors[raw.id] ?? "") : raw.lastError
            }
            return UploadItem(
                id: raw.id,
                conversationID: raw.conversationID,
                state: terminal
                    ? .failed
                    : (UploadItem.State(rawValue: raw.state) ?? .pending),
                completedSteps: raw.completedSteps,
                totalSteps: raw.totalSteps,
                createdAt: Date(timeIntervalSince1970: TimeInterval(raw.createdAtMs) / 1000),
                lastError: mergedError
            )
        }
    }

    private func publishPending() {
        onJobsChanged(pendingItems())
    }

    private func recordBodyFileURL(for uploadID: String) -> URL {
        cacheDir
            .appending(path: "uploads", directoryHint: .isDirectory)
            .appending(path: uploadID, directoryHint: .isDirectory)
            .appending(path: "record-step.json")
    }

    private func removeRecordBodyFile(for uploadID: String) {
        try? FileManager.default.removeItem(at: recordBodyFileURL(for: uploadID))
    }
}

private final class UploadSessionDelegate: NSObject, URLSessionDataDelegate, URLSessionTaskDelegate, @unchecked Sendable {
    private let identifier: String
    private let sessionToken: UUID
    private let registry: BackgroundUploadRegistry
    private let responseBuffers = Mutex<[Int: Data]>([:])

    init(identifier: String, sessionToken: UUID, registry: BackgroundUploadRegistry) {
        self.identifier = identifier
        self.sessionToken = sessionToken
        self.registry = registry
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        responseBuffers.withLock { buffers in
            buffers[dataTask.taskIdentifier, default: Data()].append(data)
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
        let body = responseBuffers.withLock { $0.removeValue(forKey: task.taskIdentifier) } ?? Data()
        guard let metadata = UploadTaskMetadata(encoded: task.taskDescription) else { return }
        let http = task.response as? HTTPURLResponse
        let status = http?.statusCode ?? 0
        let nonce = http?.value(forHTTPHeaderField: "DPoP-Nonce") ?? ""
        let wasCancelled = (error as? URLError)?.code == .cancelled
        let event = UploadTaskCompletion(
            metadata: metadata,
            taskIdentifier: task.taskIdentifier,
            statusCode: status,
            body: body,
            dpopNonce: nonce,
            transportErrorMessage: error?.localizedDescription,
            wasCancelled: wasCancelled
        )
        registry.recordCompletion(event, for: identifier, sessionToken: sessionToken)
    }

    func urlSessionDidFinishEvents(forBackgroundURLSession session: URLSession) {
        registry.finishBackgroundEvents(for: identifier, sessionToken: sessionToken)
    }
}
