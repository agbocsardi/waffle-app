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

/// Drives `MobileUploadManager` with a native background `URLSession`,
/// streaming sealed ciphertext files from disk (`uploadTask(with:fromFile:)`)
/// and persisting retry/resume state across app suspension and relaunch.
actor UploadCoordinator {
    private let session: StoredSession
    private let signer: KeychainSigner
    private let keyring: KeyringHandle
    private let cacheDir: URL
    private let listener: CoreListenerBridge
    private let customSessionConfig: URLSessionConfiguration?
    private let onJobsChanged: @Sendable ([UploadItem]) -> Void
    private let onUploadCompleted: @Sendable () -> Void
    private let onReauthRequired: @Sendable () -> Void

    private var manager: MobileUploadManager?
    private var urlSession: URLSession?
    private var delegateProxy: UploadSessionDelegate?
    private var inFlightUploadIDs: Set<String> = []
    private var retryTasks: [String: Task<Void, Never>] = [:]
    private var retryAttempts: [String: Int] = [:]
    private var isClosed = false

    init(
        session: StoredSession,
        signer: KeychainSigner,
        keyring: KeyringHandle,
        cacheDir: URL,
        listener: CoreListenerBridge,
        sessionConfiguration: URLSessionConfiguration? = nil,
        onJobsChanged: @escaping @Sendable ([UploadItem]) -> Void,
        onUploadCompleted: @escaping @Sendable () -> Void,
        onReauthRequired: @escaping @Sendable () -> Void
    ) {
        self.session = session
        self.signer = signer
        self.keyring = keyring
        self.cacheDir = cacheDir
        self.listener = listener
        self.customSessionConfig = sessionConfiguration
        self.onJobsChanged = onJobsChanged
        self.onUploadCompleted = onUploadCompleted
        self.onReauthRequired = onReauthRequired
    }

    /// Initializes `MobileUploadManager` and the background `URLSession`, then
    /// resumes any unfinished jobs persisted on disk.
    func start() async {
        guard !isClosed else { return }
        do {
            _ = try await ensureManager()
            ensureURLSession()
            publishPending()
            await resumePendingUploads()
        } catch {
            print("waffle: upload manager init failed: \(error)")
        }
    }

    func close() {
        isClosed = true
        for task in retryTasks.values {
            task.cancel()
        }
        retryTasks.removeAll()
        inFlightUploadIDs.removeAll()
        urlSession?.invalidateAndCancel()
        urlSession = nil
        delegateProxy = nil
        manager?.close()
        manager = nil
    }

    /// Prepares sealed blobs for `stagingDir` via `UploadManager.PrepareSend`,
    /// persists the queue entry, and starts background transfer of step 0.
    func enqueue(
        conversationID: String,
        stagingDir: URL,
        aspectWidth: Int64,
        aspectHeight: Int64,
        metadataJSON: Data? = nil
    ) async throws -> String {
        let manager = try await ensureManager()
        ensureURLSession()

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

        retryAttempts[uploadID] = 0
        publishPending()
        await driveNextStep(uploadID: uploadID)
        return uploadID
    }

    func pendingItems() -> [UploadItem] {
        guard let manager, let list = manager.pendingUploads() else { return [] }
        return (0..<list.len()).compactMap { index in
            guard let raw = list.get(index) else { return nil }
            return UploadItem(
                id: raw.id_,
                conversationID: raw.conversationID,
                state: UploadItem.State(rawValue: raw.state) ?? .pending,
                completedSteps: Int(raw.completedSteps),
                totalSteps: Int(raw.totalSteps),
                createdAt: Date(timeIntervalSince1970: TimeInterval(raw.createdAtMs) / 1000),
                lastError: raw.lastError
            )
        }
    }

    /// Resumes every non-failed pending upload job that is not already in flight.
    func resumePendingUploads() async {
        guard !isClosed else { return }
        let items = pendingItems()
        for item in items where item.state != .failed && item.state != .done {
            await driveNextStep(uploadID: item.id)
        }
    }

    /// Retries a specific pending or failed upload job on explicit user request.
    func retryUpload(_ uploadID: String) async {
        guard !isClosed else { return }
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts[uploadID] = 0
        await driveNextStep(uploadID: uploadID)
    }

    func cancelUpload(_ uploadID: String) async {
        retryTasks[uploadID]?.cancel()
        retryTasks[uploadID] = nil
        retryAttempts[uploadID] = nil
        inFlightUploadIDs.remove(uploadID)

        if let urlSession {
            let tasks = await urlSession.allTasks
            for task in tasks where task.taskDescription == uploadID {
                task.cancel()
            }
        }
        if let manager {
            try? await runUploadBlocking(UploadBox {
                try manager.cancelUpload(uploadID)
            })
        }
        removeRecordBodyFile(for: uploadID)
        publishPending()
    }

    // MARK: - Transfer driver

    private func driveNextStep(uploadID: String) async {
        guard !isClosed, !inFlightUploadIDs.contains(uploadID) else { return }
        guard let manager = try? await ensureManager() else { return }
        ensureURLSession()
        guard let urlSession else { return }

        inFlightUploadIDs.insert(uploadID)
        do {
            let requestSpec = try await runUploadBlocking(UploadBox {
                try manager.uploadRequest(uploadID)
            })
            guard !isClosed else {
                inFlightUploadIDs.remove(uploadID)
                return
            }
            guard let url = URL(string: requestSpec.url) else {
                inFlightUploadIDs.remove(uploadID)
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

            let task = urlSession.uploadTask(with: request, fromFile: fileURL)
            task.taskDescription = uploadID
            task.resume()
            publishPending()
        } catch {
            inFlightUploadIDs.remove(uploadID)
            let nsError = error as NSError
            if MobileIsReauthRequired(nsError) {
                onReauthRequired()
                return
            }
            publishPending()
            if MobileIsUploadRetryable(nsError) {
                scheduleRetry(uploadID: uploadID, immediate: false)
            }
        }
    }

    fileprivate func handleCompletion(
        uploadID: String,
        statusCode: Int,
        body: Data,
        dpopNonce: String,
        transportError: Error?
    ) async {
        inFlightUploadIDs.remove(uploadID)
        guard !isClosed, let manager else { return }

        if let urlError = transportError as? URLError, urlError.code == .cancelled {
            return
        }

        let effectiveStatus = transportError != nil ? 0 : statusCode
        do {
            let done = try await runUploadBlocking(UploadBox {
                var finished: ObjCBool = false
                try manager.completeUpload(
                    uploadID,
                    status: effectiveStatus,
                    body: body,
                    dpopNonce: dpopNonce,
                    ret0_: &finished
                )
                return finished.boolValue
            })

            retryAttempts[uploadID] = 0
            publishPending()

            if done {
                removeRecordBodyFile(for: uploadID)
                onUploadCompleted()
            } else {
                await driveNextStep(uploadID: uploadID)
            }
        } catch {
            let nsError = error as NSError
            publishPending()
            if MobileIsReauthRequired(nsError) {
                onReauthRequired()
                return
            }
            if MobileIsUploadRetryable(nsError) {
                let isNonceChallenge = !dpopNonce.isEmpty && (effectiveStatus == 400 || effectiveStatus == 401)
                scheduleRetry(uploadID: uploadID, immediate: isNonceChallenge)
            }
        }
    }

    private func scheduleRetry(uploadID: String, immediate: Bool) {
        let attempt = (retryAttempts[uploadID] ?? 0) + 1
        retryAttempts[uploadID] = attempt
        // Cap automatic retries per foreground cycle so offline devices don't spin;
        // foregrounding or tapping Retry resets the counter and resumes.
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
        manager = created
        return created
    }

    private func ensureURLSession() {
        guard urlSession == nil else { return }
        let config: URLSessionConfiguration
        if let customSessionConfig {
            config = customSessionConfig
        } else {
            let id = "app.waffle.ios.uploads.\(AccountStorage.accountHash(forDID: session.did).prefix(16))"
            let bg = URLSessionConfiguration.background(withIdentifier: id)
            bg.sessionSendsLaunchEvents = true
            bg.isDiscretionary = false
            bg.waitsForConnectivity = true
            config = bg
        }
        let proxy = UploadSessionDelegate { [weak self] uploadID, status, data, nonce, error in
            Task { [weak self] in
                await self?.handleCompletion(
                    uploadID: uploadID,
                    statusCode: status,
                    body: data,
                    dpopNonce: nonce,
                    transportError: error
                )
            }
        }
        delegateProxy = proxy
        urlSession = URLSession(configuration: config, delegate: proxy, delegateQueue: nil)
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
    typealias CompletionHandler = @Sendable (String, Int, Data, String, Error?) -> Void

    private let onComplete: CompletionHandler
    private let responseBuffers = Mutex<[Int: Data]>([:])

    init(onComplete: @escaping CompletionHandler) {
        self.onComplete = onComplete
    }

    func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
        responseBuffers.withLock { buffers in
            buffers[dataTask.taskIdentifier, default: Data()].append(data)
        }
    }

    func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
        let body = responseBuffers.withLock { $0.removeValue(forKey: task.taskIdentifier) } ?? Data()
        guard let uploadID = task.taskDescription, !uploadID.isEmpty else { return }
        let http = task.response as? HTTPURLResponse
        let status = http?.statusCode ?? 0
        let nonce = http?.value(forHTTPHeaderField: "DPoP-Nonce") ?? ""
        onComplete(uploadID, status, body, nonce, error)
    }
}
