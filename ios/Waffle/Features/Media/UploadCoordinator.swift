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
        var session: URLSession?
        var delegate: UploadSessionDelegate?
        var completionHandler: (@Sendable () -> Void)?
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
            if entry.session == nil {
                let (session, delegate) = Self.makeBackgroundSession(identifier: identifier, registry: self)
                entry.session = session
                entry.delegate = delegate
            }
            table[identifier] = entry
        }
    }

    /// Attaches an active `UploadCoordinator` consumer to `identifier`, returning
    /// the live `URLSession` and any events buffered before attachment.
    func attach(
        identifier: String,
        customConfiguration: URLSessionConfiguration?,
        consumer: @escaping @Sendable (UploadTaskCompletion) -> Void
    ) -> (session: URLSession, buffered: [UploadTaskCompletion]) {
        entries.withLock { table in
            var entry = table[identifier] ?? Entry()
            entry.consumer = consumer
            if entry.session == nil {
                if let customConfiguration {
                    let delegate = UploadSessionDelegate(identifier: identifier, registry: self)
                    let session = URLSession(configuration: customConfiguration, delegate: delegate, delegateQueue: nil)
                    entry.session = session
                    entry.delegate = delegate
                } else {
                    let (session, delegate) = Self.makeBackgroundSession(identifier: identifier, registry: self)
                    entry.session = session
                    entry.delegate = delegate
                }
            }
            let buffered = entry.bufferedEvents
            entry.bufferedEvents.removeAll()
            table[identifier] = entry
            return (entry.session!, buffered)
        }
    }

    /// Detaches the coordinator and invalidates the session on sign-out/close.
    func detachAndInvalidate(identifier: String) {
        let removed: Entry? = entries.withLock { table in
            table.removeValue(forKey: identifier)
        }
        removed?.session?.invalidateAndCancel()
        removed?.completionHandler?()
    }

    fileprivate func recordCompletion(_ event: UploadTaskCompletion, for identifier: String) {
        let consumer: (@Sendable (UploadTaskCompletion) -> Void)? = entries.withLock { table in
            var entry = table[identifier] ?? Entry()
            if let consumer = entry.consumer {
                return consumer
            }
            entry.bufferedEvents.append(event)
            table[identifier] = entry
            return nil
        }
        consumer?(event)
    }

    fileprivate func finishBackgroundEvents(for identifier: String) {
        let handler: (@Sendable () -> Void)? = entries.withLock { table in
            guard var entry = table[identifier] else { return nil }
            let handler = entry.completionHandler
            entry.completionHandler = nil
            table[identifier] = entry
            return handler
        }
        handler?()
    }

    private static func makeBackgroundSession(
        identifier: String,
        registry: BackgroundUploadRegistry
    ) -> (URLSession, UploadSessionDelegate) {
        let config = URLSessionConfiguration.background(withIdentifier: identifier)
        config.sessionSendsLaunchEvents = true
        config.isDiscretionary = false
        config.waitsForConnectivity = true
        let delegate = UploadSessionDelegate(identifier: identifier, registry: registry)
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
        if urlSession != nil {
            registry.detachAndInvalidate(identifier: sessionIdentifier)
            urlSession = nil
        }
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
        _ = attachSession()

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
    func resumePendingUploads() async {
        guard !isClosed else { return }
        await reconcileInFlightTasks()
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
        var active: [String: Int] = [:]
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
        _ = attachSession()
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
        let uploadID = event.metadata.uploadID
        let completedStep = event.metadata.stepIndex

        if inFlightSteps[uploadID] == completedStep {
            inFlightSteps.removeValue(forKey: uploadID)
        }
        guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
        if event.wasCancelled { return }

        guard let manager = try? await ensureManager() else { return }

        // Step-identity guard: verify this completion matches the job's current
        // first incomplete step (`completedSteps`) so a late/duplicate response
        // can NEVER advance step N+1 or falsely complete a record step.
        guard let currentJob = pendingItems().first(where: { $0.id == uploadID }),
              currentJob.state != .done,
              currentJob.state != .failed,
              currentJob.completedSteps == completedStep else {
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

            guard !isClosed, !cancelledUploadIDs.contains(uploadID) else { return }
            retryAttempts[uploadID] = 0
            localErrors.removeValue(forKey: uploadID)
            publishPending()

            if done {
                removeRecordBodyFile(for: uploadID)
                onUploadCompleted()
            } else {
                await driveNextStep(uploadID: uploadID)
            }
        } catch {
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
                // Surface non-retryable errors (e.g. receipt mismatch / decode
                // error) truthfully even if core leaves `lastError` blank.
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
    private let registry: BackgroundUploadRegistry
    private let responseBuffers = Mutex<[Int: Data]>([:])

    init(identifier: String, registry: BackgroundUploadRegistry) {
        self.identifier = identifier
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
        registry.recordCompletion(event, for: identifier)
    }

    func urlSessionDidFinishEvents(forBackgroundURLSession session: URLSession) {
        registry.finishBackgroundEvents(for: identifier)
    }
}
