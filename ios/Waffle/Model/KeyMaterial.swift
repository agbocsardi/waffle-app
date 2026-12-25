import Foundation
import WaffleCore

enum RemoteKeyBackupLookup: Equatable, Sendable {
    case found(Data)
    case missing
}

enum KeyringRestoreOutcome: Equatable, Sendable {
    case restored
    case cancelled
    case failed(String)
}

/// Core-backed key publication/discovery operations for one signed-in account.
/// Tests provide a controllable fake to exercise restore-before-create and
/// publication retry interleavings without network access.
protocol AccountKeyBackend: Sendable {
    func lookupKeyBackup() async throws -> RemoteKeyBackupLookup
    func publishDeclaration() async throws
    func publishKeyBackup(_ backupJSON: Data) async throws
    func publishMemberKey(conversationID: String) async throws
}

struct CoreAccountKeyBackend: AccountKeyBackend {
    let core: WaffleCore
    let viewerDID: String

    func lookupKeyBackup() async throws -> RemoteKeyBackupLookup {
        do {
            let data = try await core.fetchKeyBackup(viewerDID: viewerDID)
            guard !data.isEmpty else {
                throw CoreError.unavailable("your key backup")
            }
            return .found(data)
        } catch {
            if CoreErrorClassifier.isKeyBackupNotFound(error) {
                return .missing
            }
            throw error
        }
    }

    func publishDeclaration() async throws {
        try await core.publishDeclaration(viewerDID: viewerDID)
    }

    func publishKeyBackup(_ backupJSON: Data) async throws {
        try await core.publishKeyBackup(viewerDID: viewerDID, backupJSON: backupJSON)
    }

    func publishMemberKey(conversationID: String) async throws {
        try await core.publishMemberKey(viewerDID: viewerDID, conversationID: conversationID)
    }
}

/// Owns the per-account key identity lifecycle: never creates a replacement
/// keyring when a remote backup exists or when local state is damaged, tracks
/// which public key material has actually been published, and retries pending
/// publication without overwriting a user's passphrase-protected remote backup.
actor KeyMaterialManager {
    enum BootstrapOutcome: Equatable, Sendable {
        case ready
        case restoreRequired(reason: String)
        case failed(message: String)
    }

    enum ManagerError: Error, LocalizedError, Equatable {
        case noRemoteBackup
        case noLocalKeyring
        case missingBackupData

        var errorDescription: String? {
            switch self {
            case .noRemoteBackup:
                "No encryption key backup was found for this account."
            case .noLocalKeyring:
                "Unlock your encryption keys first."
            case .missingBackupData:
                "The local encryption key backup is unavailable."
            }
        }
    }

    private enum RemoteBackupState {
        case unknown
        case found
        case missing
    }

    private let did: String
    private let backend: AccountKeyBackend
    private let classifier: CoreErrorClassifier
    private var keyring: KeyringHandle?
    private var declarationPublished = false
    private var backupPublished = false
    private var remoteBackupState: RemoteBackupState = .unknown
    private var publishedMemberKeys: Set<String> = []
    private var isPublishing = false
    private var publishWaiters: [CheckedContinuation<Void, Never>] = []
    private var isBootstrapping = false
    private var bootstrapWaiters: [CheckedContinuation<Void, Never>] = []
    /// Incremented whenever a different keyring identity is adopted so an
    /// in-flight publication pass for the old keyring cannot mark the new
    /// keyring's records as already published.
    private var keyGeneration: UInt64 = 0

    init(did: String, backend: AccountKeyBackend, classifier: CoreErrorClassifier = .live) {
        self.did = did
        self.backend = backend
        self.classifier = classifier
    }

    func currentKeyring() -> KeyringHandle? {
        keyring
    }

    /// Loads the local keyring when present. Only when none exists locally does
    /// it ask the account (via `FetchKeyBackup`): a found backup requires an
    /// explicit restore; a genuinely missing backup permits creating the first
    /// keyring. Damaged local state and lookup failures never create new keys.
    func bootstrap() async -> BootstrapOutcome {
        while isBootstrapping {
            await withCheckedContinuation { continuation in
                bootstrapWaiters.append(continuation)
            }
        }
        if keyring != nil {
            return .ready
        }
        isBootstrapping = true
        defer {
            isBootstrapping = false
            let waiters = bootstrapWaiters
            bootstrapWaiters.removeAll()
            for waiter in waiters {
                waiter.resume()
            }
        }

        let initialGeneration = keyGeneration
        let local: MobileKeyring?
        do {
            local = try KeyringStore.load(forDID: did)
        } catch {
            return .restoreRequired(reason: "Local encryption keys are damaged. Restore them from your backup.")
        }
        if let local {
            adopt(KeyringHandle(raw: local), remoteBackupWasPresent: nil)
            return .ready
        }

        do {
            switch try await backend.lookupKeyBackup() {
            case .found:
                guard initialGeneration == keyGeneration else {
                    return keyring != nil ? .ready : .failed(message: "Key state changed during discovery.")
                }
                return .restoreRequired(
                    reason: "This account already has encryption keys. Restore them with your backup passphrase before adding a new key."
                )
            case .missing:
                guard initialGeneration == keyGeneration else {
                    return keyring != nil ? .ready : .failed(message: "Key state changed during discovery.")
                }
                let created = try KeyringStore.createAndSave(forDID: did)
                // Installing a newly created keyring is an identity change:
                // increment generation/reset publication state just like adopt.
                adopt(KeyringHandle(raw: created), remoteBackupWasPresent: false)
                return .ready
            }
        } catch {
            guard initialGeneration == keyGeneration else {
                return keyring != nil ? .ready : .failed(message: error.localizedDescription)
            }
            return .failed(message: error.localizedDescription)
        }
    }

    /// Restores from the account's remote keyBackup record. The remote backup
    /// is never overwritten during restore; declaration/member-key publication
    /// may then proceed.
    func restoreRemote(passphrase: String) async throws -> KeyringHandle {
        let initialGeneration = keyGeneration
        switch try await backend.lookupKeyBackup() {
        case .missing:
            throw ManagerError.noRemoteBackup
        case .found(let backupJSON):
            guard initialGeneration == keyGeneration else {
                throw CancellationError()
            }
            let restored = try KeyringStore.restore(
                forDID: did,
                passphrase: passphrase,
                backupJSON: backupJSON
            )
            guard initialGeneration == keyGeneration else {
                throw CancellationError()
            }
            let handle = KeyringHandle(raw: restored)
            adopt(handle, remoteBackupWasPresent: true)
            return handle
        }
    }

    /// Adopts a keyring restored from a local/pasted backup or an earlier
    /// successful restore.
    func adoptRestored(_ handle: KeyringHandle) {
        adopt(handle, remoteBackupWasPresent: nil)
    }

    private func adopt(_ handle: KeyringHandle, remoteBackupWasPresent: Bool?) {
        keyGeneration &+= 1
        keyring = handle
        declarationPublished = false
        publishedMemberKeys.removeAll()
        if let remoteBackupWasPresent {
            remoteBackupState = remoteBackupWasPresent ? .found : .missing
            backupPublished = remoteBackupWasPresent
        } else {
            remoteBackupState = .unknown
            backupPublished = false
        }
    }

    /// Publishes the passphrase-sealed backup record explicitly created by the
    /// user and remembers that the remote backup must not be overwritten by the
    /// local recovery-sealed bundle on a later launch.
    func publishPassphraseBackup(_ backupJSON: Data) async throws {
        let generation = keyGeneration
        try await backend.publishKeyBackup(backupJSON)
        guard generation == keyGeneration, keyring != nil else { return }
        remoteBackupState = .found
        backupPublished = true
    }

    /// Publishes every still-pending public key record. Declaration and backup
    /// are attempted independently of member keys; a transient failure leaves
    /// only that item pending for the next sync/foreground attempt. Returns the
    /// first error encountered (and stops early on re-authentication).
    func publishPending(conversationIDs: [String]) async -> Error? {
        guard keyring != nil else { return nil }
        while isPublishing {
            await withCheckedContinuation { continuation in
                publishWaiters.append(continuation)
            }
        }
        guard keyring != nil else { return nil }
        isPublishing = true
        let generation = keyGeneration
        defer {
            isPublishing = false
            let waiters = publishWaiters
            publishWaiters.removeAll()
            for waiter in waiters {
                waiter.resume()
            }
        }

        var firstError: Error?

        if !declarationPublished {
            do {
                try await backend.publishDeclaration()
                guard generation == keyGeneration else { return nil }
                declarationPublished = true
            } catch {
                guard generation == keyGeneration else { return nil }
                firstError = error
                if classifier.isReauthRequired(error) { return firstError }
            }
        }

        if !backupPublished {
            if remoteBackupState == .unknown {
                do {
                    switch try await backend.lookupKeyBackup() {
                    case .found:
                        guard generation == keyGeneration else { return nil }
                        remoteBackupState = .found
                        backupPublished = true
                    case .missing:
                        guard generation == keyGeneration else { return nil }
                        remoteBackupState = .missing
                    }
                } catch {
                    guard generation == keyGeneration else { return nil }
                    firstError = firstError ?? error
                    if classifier.isReauthRequired(error) { return firstError }
                    return firstError
                }
            }
            if !backupPublished, remoteBackupState == .missing {
                do {
                    guard let backupJSON = try KeyringStore.sealedBackupJSON(forDID: did) else {
                        throw ManagerError.missingBackupData
                    }
                    try await backend.publishKeyBackup(backupJSON)
                    guard generation == keyGeneration else { return nil }
                    backupPublished = true
                } catch {
                    guard generation == keyGeneration else { return nil }
                    firstError = firstError ?? error
                    if classifier.isReauthRequired(error) { return firstError }
                }
            }
        }

        for conversationID in conversationIDs where !publishedMemberKeys.contains(conversationID) {
            guard generation == keyGeneration else { return nil }
            do {
                try await backend.publishMemberKey(conversationID: conversationID)
                guard generation == keyGeneration else { return nil }
                publishedMemberKeys.insert(conversationID)
            } catch {
                guard generation == keyGeneration else { return nil }
                firstError = firstError ?? error
                if classifier.isReauthRequired(error) { return firstError }
            }
        }
        return firstError
    }

    /// Test/diagnostic view of publication progress.
    func publishedMemberKeyCount() -> Int {
        publishedMemberKeys.count
    }
}
