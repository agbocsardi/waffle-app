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
    let statusCode: Int
    let body: Data
    let dpopNonce: String
    let transportErrorMessage: String?
    let wasCancelled: Bool
}

/// Process-wide registry that reconnects background `URLSession` instances at
/// launch (`application(_:handleEventsForBackgroundURLSession:completionHandler:)`),
/// buffers any completions that arrive before `UploadCoordinator` attaches, and
/// invokes the system completion handler exactly once when
/// `urlSessionDidFinishEvents(forBackgroundURLSession:)` fires.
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

    private let entries = Mutex<[String: Entry]>([:])

    static func sessionIdentifier(forDID did: String) -> String {
        "app.waffle.ios.uploads.\(AccountStorage.accountHash(forDID: did).prefix(16))"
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
        entries.withLock { table in
            var entry = table[identifier] ?? Entry()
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
            table[identifier] = entry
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
        let result: (URLSession, UUID, [UploadTaskCompletion], (@Sendable () -> Void)?) = entries.withLock { table in
            var entry = table[identifier] ?? Entry()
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
            table[identifier] = entry
            return (entry.session!, entry.sessionToken, buffered, readyHandler)
        }
        result.3?()
        return (result.0, result.1, result.2)
    }

    /// Detaches the coordinator and invalidates the session on sign-out/close.
    /// Any late callbacks carrying the old `sessionToken` are ignored.
    func detachAndInvalidate(identifier: String) {
        let removed: Entry? = entries.withLock { table in
            table.removeValue(forKey: identifier)
        }
        removed?.session?.invalidateAndCancel()
        removed?.completionHandler?()
    }

    /// Invalidates any background-launched session entries that never received
    /// an active `UploadCoordinator` consumer (e.g. launch-time reauth or
    /// signed-out app launch), invoking their stored completion handlers so iOS
    /// is never hung waiting for completion.
    func detachAllOrphans() {
        let orphans: [Entry] = entries.withLock { table in
            let orphanKeys = table.compactMap { key, entry in
                entry.consumer == nil ? key : nil
            }
            return orphanKeys.compactMap { table.removeValue(forKey: $0) }
        }
        for entry in orphans {
            entry.session?.invalidateAndCancel()
            entry.completionHandler?()
        }
    }

    /// Marks one delivered/buffered event as fully processed by `UploadCoordinator`,
    /// ignoring stale `sessionToken`s from previously closed coordinators.
    func markEventProcessed(for identifier: String, sessionToken: UUID) {
        let handler: (@Sendable () -> Void)? = entries.withLock { table in
            guard var entry = table[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.pendingEventsToProcess = max(0, entry.pendingEventsToProcess - 1)
            let ready = Self.takeHandlerIfReady(&entry)
            table[identifier] = entry
            return ready
        }
        handler?()
    }

    func recordCompletion(_ event: UploadTaskCompletion, for identifier: String, sessionToken: UUID) {
        let consumer: (@Sendable (UploadTaskCompletion) -> Void)? = entries.withLock { table in
            guard var entry = table[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.pendingEventsToProcess += 1
            if let consumer = entry.consumer {
                table[identifier] = entry
                return consumer
            }
            entry.bufferedEvents.append(event)
            table[identifier] = entry
            return nil
        }
        consumer?(event)
    }

    func finishBackgroundEvents(for identifier: String, sessionToken: UUID) {
        let handler: (@Sendable () -> Void)? = entries.withLock { table in
            guard var entry = table[identifier], entry.sessionToken == sessionToken else {
                return nil
            }
            entry.didFinishSystemEvents = true
            let ready = Self.takeHandlerIfReady(&entry)
            table[identifier] = entry
            return ready
        }
        handler?()
    }

    /// Returns the active session token for `identifier` (for testing).
    func activeSessionToken(for identifier: String) -> UUID? {
        entries.withLock { $0[identifier]?.sessionToken }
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

/// Drives `MobileUploadManager` with a native background `URLSession`,
/// streaming sealed ciphertext files from disk (`uploadTask(with:fromFile:)`)
/// with step-identity validation, launch-time task reconciliation, cancel
/// fencing, and truthful status reporting.
actor UploadCoordinator {
    private var session: StoredSession
    private let signer: KeychainSigner
    private var keyring: KeyringHandle
    private let cacheDir: URL
    private let listener: CoreListenerBridge
    private let sessionIdentifier: String
    private let customSessionConfig: URLSessionConfiguration?
    private let registry: BackgroundUploadRegistry
    private let onJobsChanged: @Sendable ([UploadItem]) -> Void
    private let onUploadCompleted: @Sendable () -> Void
    private let onReauthRequired: @Sendable () -> Void

    private var manager: MobileUploadManager?
    private var urlSession: URLSession?
    private var attachedSessionToken: UUID?
    /// Tracks active step index per upload ID so duplicate tasks are never started.
    private var inFlightSteps: [String: Int] = [:]
    /// Synchronous cancel fence: set BEFORE any await in `cancelUpload`.
    private var cancelledUploadIDs: Set<String> = []
    /// Local non-retryable error messages when core leaves `lastError` empty.
    private var localErrors: [String: String] = [:]
    private var retryTasks: [String: Task<Void, Never>] = [:]
    private var retryAttempts: [String: Int] = [:]
    private var isClosed = false

    init(
        session: StoredSession,
        signer: KeychainSigner,
        keyring: KeyringHandle,
        cacheDir: URL,
        listener: CoreListenerBridge,
        sessionIdentifier: String? = nil,
        sessionConfiguration: URLSessionConfiguration? = nil,
        registry: BackgroundUploadRegistry = .shared,
        onJobsChanged: @escaping @Sendable ([UploadItem]) -> Void,
        onUploadCompleted: @escaping @Sendable () -> Void,
        onReauthRequired: @escaping @Sendable () -> Void
    ) {
        self.session = session
        self.signer = signer
        self.keyring = keyring
        self.cacheDir = cacheDir
        self.listener = listener
        self.sessionIdentifier = sessionIdentifier ?? BackgroundUploadRegistry.sessionIdentifier(forDID: session.did)
        self.customSessionConfig = sessionConfiguration
        self.registry = registry
        self.onJobsChanged = onJobsChanged
        self.onUploadCompleted = onUploadCompleted
        self.onReauthRequired = onReauthRequired
    }

    /// Initializes `MobileUploadManager`, attaches to the background `URLSession`,
    /// reconciles any existing/restored tasks, replays buffered launch events,
    /// and resumes remaining queued jobs without issuing duplicates.
    func start() async {
        guard !isClosed else { return }
        do {
            _ = try await ensureManager()
            guard !isClosed else { return }
            let buffered = attachSession()
            await reconcileInFlightTasks()
            for event in buffered {
                await handleCompletion(event)
            }
            publishPending()
            await resumePendingUploads()
        } catch {
            print("waffle: upload manager init failed: \(error)")
        }
    }

    /// Updates the Go `UploadManager`'s session when a peer client (e.g.
    /// `WaffleClient` or `AuthService`) rotates the OAuth token, keeping the
    /// persisted queue and background `URLSession` intact.
    func updateSession(_ updated: StoredSession) {
        guard !isClosed, updated.did == session.did, updated != session else { return }
        session = updated
        // Rebuild manager lazily on next call so it picks up the rotated
        // access/refresh tokens without interrupting in-flight URLSession tasks.
        manager?.close()
        manager = nil
    }

    /// Attaches a restored keyring to the upload manager.
    func updateKeyring(_ updated: KeyringHandle) {
        guard !isClosed else { return }
        keyring = updated
        manager?.attach(updated.raw)
    }

    func close() {
        isClosed = true
        for task in retryTasks.values {
            task.cancel()
        }
        retryTasks.removeAll()
        inFlightSteps.removeAll()
        cancelledUploadIDs.removeAll()
        localErrors.removeAll()
        // Always detach unconditionally so a coordinator closing after a
        // pre-attach failure never leaks a launch-registered background session.
        registry.detachAndInvalidate(identifier: sessionIdentifier)
        urlSession = nil
        attachedSessionToken = nil
        manager?.close()
        manager = nil
    }

    /// Prepares sealed blobs for `stagingDir` via `UploadManager.PrepareSend`,
    /// persists the queue entry, and starts background transfer of step 0.
    /// Rechecks `isClosed` after awaits so an account switch/sign-out mid-staging
    /// immediately cancels and discards the orphaned job.
    func enqueue(
        conversationID: String,
        stagingDir: URL,
        aspectWidth: Int64,
        aspectHeight: Int64,
        metadataJSON: Data? = nil
    ) async throws -> String {
        guard !isClosed else { throw CancellationError() }
        let manager = try await ensureManager()
        guard !isClosed else { throw CancellationError() }
        let buffered = attachSession()
        for event in buffered {
            await handleCompletion(event)
        }
        guard !isClosed else { throw CancellationError() }

        let stagingPath = stagingDir.path(percentEncoded: false)
        let uploadID = try await runUploadBlocking(UploadBox {
            var error: NSError?
            let id = manager.prepareSend(
                conversationID,
                stagingDir: stagingPath,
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
        })

        // If closed/signed out while PrepareSend was running, cancel immediately.
        if isClosed {
            try? await runUploadBlocking(UploadBox {
                try manager.cancelUpload(uploadID)
            })
            throw CancellationError()
        }

        cancelledUploadIDs.remove(uploadID)
        localErrors.removeValue(forKey: uploadID)
        retryAttempts[uploadID] = 0
        publishPending()
        await driveNextStep(uploadID: uploadID)
        return uploadID
    }

    func pendingItems() -> [UploadItem] {
        guard let manager, let list = manager.pendingUploads() else { return [] }
        return (0..<list.len()).compactMap { index in
            guard let raw = list.get(index) else { return nil }
            if cancelledUploadIDs.contains(raw.id_) {
                return nil
            }
            let mergedError = raw.lastError.isEmpty ? (localErrors[raw.id_] ?? "") : raw.lastError
            return UploadItem(
                id: raw.id_,
                conversationID: raw.conversationID,
                state: UploadItem.State(rawValue: raw.state) ?? .pending,
                completedSteps: Int(raw.completedSteps),
                totalSteps: Int(raw.totalSteps),
                createdAt: Date(timeIntervalSince1970: TimeInterval(raw.createdAtMs) / 1000),
                lastError: mergedError
            )
        }
    }

    /// Reconciles active `URLSession` tasks and resumes every non-failed,
    /// non-cancelled pending upload job that is not already in flight.
    /// Re-initializes the manager/session if an earlier `start()` failed.
    func resumePendingUploads() async {
        guard !isClosed else { return }
        _ = try? await ensureManager()
        guard !isClosed else { return }
        let buffered = attachSession()
        await reconcileInFlightTasks()
        for event in buffered {
            await handleCompletion(event)
        }
        let items = pendingItems()
        for item in items where item.state != .failed && item.state != .done {
            await driveNextStep(uploadID: item.id)
        }
    }

    /// Retries a pending/stalled upload job on explicit user request.
    /// Permanent `.failed` jobs are not retried because `core/uploads` does not
    /// currently expose a requeue API.
    func retryUpload(_ uploadID: String) async {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
        if let job = pendingItems().first(where: { $0.id == uploadID }), job.state == .failed {
            return
        }
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts[uploadID] = 0
        localErrors.removeValue(forKey: uploadID)
        await driveNextStep(uploadID: uploadID)
    }

    /// Marks `uploadID` cancelled synchronously BEFORE any await so no in-flight
    /// completion or retry can advance or publish it while tasks are torn down.
    func cancelUpload(_ uploadID: String) async {
        cancelledUploadIDs.insert(uploadID)
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts[uploadID] = nil
        inFlightSteps.removeValue(forKey: uploadID)
        localErrors.removeValue(forKey: uploadID)
        publishPending()

        if let urlSession {
            let tasks = await urlSession.allTasks
            for task in tasks {
                if let meta = UploadTaskMetadata(encoded: task.taskDescription), meta.uploadID == uploadID {
                    task.cancel()
                }
            }
        }
        if let manager = try? await ensureManager() {
            try? await runUploadBlocking(UploadBox {
                try manager.cancelUpload(uploadID)
            })
        }
        removeRecordBodyFile(for: uploadID)
        publishPending()
    }

    // MARK: - Reconciliation & transfer driver

    private func reconcileInFlightTasks() async {
        guard let urlSession else { return }
        let tasks = await urlSession.allTasks
        // Preserve in-progress local reservations (-1) while merging active tasks.
        var active = inFlightSteps.filter { $0.value == -1 }
        for task in tasks {
            guard task.state == .running || task.state == .suspended else { continue }
            guard let meta = UploadTaskMetadata(encoded: task.taskDescription) else { continue }
            if cancelledUploadIDs.contains(meta.uploadID) {
                task.cancel()
                continue
            }
            active[meta.uploadID] = meta.stepIndex
        }
        inFlightSteps = active
    }

    private func driveNextStep(uploadID: String) async {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID), inFlightSteps[uploadID] == nil else {
            return
        }
        guard let manager = try? await ensureManager() else { return }
        let buffered = attachSession()
        for event in buffered {
            await handleCompletion(event)
        }
        guard !isClosed, !cancelledUploadIDs.contains(uploadID), inFlightSteps[uploadID] == nil else {
            return
        }
        guard let urlSession else { return }

        // Reserve slot before awaiting UploadRequest so concurrent drives cannot duplicate.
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
                inFlightSteps.removeValue(forKey: uploadID)
                localErrors[uploadID] = "Invalid upload URL."
                publishPending()
                return
            }

            var request = URLRequest(url: url)
            request.httpMethod = requestSpec.method.isEmpty ? "POST" : requestSpec.method
            if !requestSpec.contentType.isEmpty {
                request.setValue(requestSpec.contentType, forHTTPHeaderField: "Content-Type")
            }
            if !requestSpec.authorization.isEmpty {
                request.setValue(requestSpec.authorization, forHTTPHeaderField: "Authorization")
            }
            if !requestSpec.dPoP.isEmpty {
                request.setValue(requestSpec.dPoP, forHTTPHeaderField: "DPoP")
            }

            let fileURL: URL
            if !requestSpec.bodyPath.isEmpty {
                fileURL = URL(filePath: requestSpec.bodyPath)
            } else {
                let recordFile = recordBodyFileURL(for: uploadID)
                try FileManager.default.createDirectory(
                    at: recordFile.deletingLastPathComponent(),
                    withIntermediateDirectories: true
                )
                try (requestSpec.bodyBytes ?? Data()).write(to: recordFile, options: .atomic)
                fileURL = recordFile
            }

            guard !isClosed, !cancelledUploadIDs.contains(uploadID) else {
                inFlightSteps.removeValue(forKey: uploadID)
                return
            }

            let metadata = UploadTaskMetadata(uploadID: uploadID, stepIndex: requestSpec.stepIndex)
            inFlightSteps[uploadID] = metadata.stepIndex
            let task = urlSession.uploadTask(with: request, fromFile: fileURL)
            task.taskDescription = metadata.encoded
            task.resume()
            publishPending()
        } catch {
            inFlightSteps.removeValue(forKey: uploadID)
            let nsError = error as NSError
            if MobileIsReauthRequired(nsError) {
                onReauthRequired()
                return
            }
            localErrors[uploadID] = error.localizedDescription
            publishPending()
            if MobileIsUploadRetryable(nsError) {
                scheduleRetry(uploadID: uploadID, immediate: false)
            }
        }
    }

    func handleCompletion(_ event: UploadTaskCompletion) async {
        let token = attachedSessionToken
        defer {
            if let token {
                registry.markEventProcessed(for: sessionIdentifier, sessionToken: token)
            }
        }

        let uploadID = event.metadata.uploadID
        let completedStep = event.metadata.stepIndex

        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else {
            if inFlightSteps[uploadID] == completedStep {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            return
        }

        if event.wasCancelled {
            if inFlightSteps[uploadID] == completedStep {
                inFlightSteps.removeValue(forKey: uploadID)
            }
            // Non-user URLSession cancellation: retry rather than stranding the job.
            scheduleRetry(uploadID: uploadID, immediate: false)
            return
        }

        // Keep the slot reserved while awaiting ensureManager / completeUpload so
        // concurrent resumePendingUploads cannot issue a duplicate task.
        let prevSlot = inFlightSteps[uploadID]
        inFlightSteps[uploadID] = -1

        func releaseSlot() {
            if inFlightSteps[uploadID] == -1 {
                inFlightSteps.removeValue(forKey: uploadID)
            }
        }

        guard let manager = try? await ensureManager() else {
            releaseSlot()
            localErrors[uploadID] = "Upload queue unavailable; retrying…"
            publishPending()
            scheduleRetry(uploadID: uploadID, immediate: false)
            return
        }

        // Step-identity guard: verify this completion matches the job's current
        // first incomplete step (`completedSteps`) so a late/duplicate response
        // can NEVER advance step N+1 or falsely complete a record step.
        guard let currentJob = pendingItems().first(where: { $0.id == uploadID }),
              currentJob.state != .done,
              currentJob.state != .failed else {
            releaseSlot()
            return
        }
        guard currentJob.completedSteps == completedStep else {
            releaseSlot()
            // Restore real step reservation if another task was already running;
            // otherwise drive the actual current step so it is never stranded.
            if let prevSlot, prevSlot != completedStep, prevSlot >= 0 {
                inFlightSteps[uploadID] = prevSlot
            } else {
                await driveNextStep(uploadID: uploadID)
            }
            return
        }

        let effectiveStatus = event.transportErrorMessage != nil ? 0 : event.statusCode
        do {
            let done = try await runUploadBlocking(UploadBox {
                var finished: ObjCBool = false
                try manager.completeUpload(
                    uploadID,
                    status: effectiveStatus,
                    body: event.body,
                    dpopNonce: event.dpopNonce,
                    ret0_: &finished
                )
                return finished.boolValue
            })

            releaseSlot()
            guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
            retryAttempts[uploadID] = 0
            localErrors.removeValue(forKey: uploadID)
            publishPending()

            if done {
                retryTasks[uploadID]?.cancel()
                retryTasks.removeValue(forKey: uploadID)
                retryAttempts.removeValue(forKey: uploadID)
                removeRecordBodyFile(for: uploadID)
                onUploadCompleted()
            } else {
                await driveNextStep(uploadID: uploadID)
            }
        } catch {
            releaseSlot()
            let nsError = error as NSError
            if MobileIsReauthRequired(nsError) {
                publishPending()
                onReauthRequired()
                return
            }
            if MobileIsUploadRetryable(nsError) {
                localErrors[uploadID] = event.transportErrorMessage ?? error.localizedDescription
                publishPending()
                let isNonceChallenge = !event.dpopNonce.isEmpty && (effectiveStatus == 400 || effectiveStatus == 401)
                scheduleRetry(uploadID: uploadID, immediate: isNonceChallenge)
            } else {
                localErrors[uploadID] = error.localizedDescription
                publishPending()
            }
        }
    }

    private func scheduleRetry(uploadID: String, immediate: Bool) {
        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
        let attempt = (retryAttempts[uploadID] ?? 0) + 1
        retryAttempts[uploadID] = attempt
        guard attempt <= 6 else { return }

        let delaySeconds: Double = immediate && attempt <= 2
            ? 0.25
            : min(30.0, pow(2.0, Double(attempt - 1)))

        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delaySeconds))
            guard !Task.isCancelled else { return }
            await self?.driveNextStep(uploadID: uploadID)
        }
    }

    // MARK: - Helpers

    private func ensureManager() async throws -> MobileUploadManager {
        if let manager {
            return manager
        }
        await CoreSetup.ready()
        guard !isClosed else { throw CancellationError() }
        if let manager {
            return manager
        }
        try AccountStorage.ensureDirectory(cacheDir)
        let coreSession = session.coreSession()
        let path = cacheDir.path(percentEncoded: false)
        let signer = self.signer
        let listener = self.listener
        let keyring = self.keyring
        let created = try await runUploadBlocking(UploadBox {
            var error: NSError?
            guard let mgr = MobileNewUploadManager(coreSession, signer, path, listener, &error) else {
                throw error ?? CoreError.unavailable("the upload manager")
            }
            mgr.attach(keyring.raw)
            return mgr
        })
        if isClosed {
            created.close()
            throw CancellationError()
        }
        manager = created
        return created
    }

    private func attachSession() -> [UploadTaskCompletion] {
        if urlSession != nil { return [] }
        let attached = registry.attach(
            identifier: sessionIdentifier,
            customConfiguration: customSessionConfig,
            consumer: { [weak self] event in
                Task { [weak self] in
                    await self?.handleCompletion(event)
                }
            }
        )
        urlSession = attached.session
        attachedSessionToken = attached.sessionToken
        return attached.buffered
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
