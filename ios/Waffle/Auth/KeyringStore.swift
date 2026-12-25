import Foundation
import WaffleCore

/// Sendable handle for a Go `MobileKeyring` (which synchronizes all internal
/// access behind an `RWMutex` in `core/mobile/keys.go`).
struct KeyringHandle: @unchecked Sendable {
    let raw: MobileKeyring
}

/// Persists a user's post-quantum `MobileKeyring` atomically in a single
/// device-only Keychain item using the core's recovery-backup APIs
/// (`SealBackupWithRecovery` / `OpenKeyringWithRecovery`). Private key bytes
/// never leave Go in plaintext.
enum KeyringStore {
    /// Atomic single-item Keychain service holding both recoveryKey and backupJSON.
    static let bundleService = "app.waffle.keyring.bundle"
    /// Legacy two-item services kept only for one-time read migration & cleanup.
    static let legacyRecoveryService = "app.waffle.keyring.recovery"
    static let legacyBackupService = "app.waffle.keyring.backup"

    private struct StoredBundle: Codable {
        let version: Int
        let recoveryKey: Data
        let backupJSON: Data
    }

    enum StoreError: Error, LocalizedError, Equatable {
        case invalidDID
        case corruptedBackup
        case incompleteLegacyBackup
        case core(String)

        var errorDescription: String? {
            switch self {
            case .invalidDID:
                "Missing account DID for encryption keyring."
            case .corruptedBackup:
                "Local encryption keyring data is corrupted. Restore from your passphrase backup."
            case .incompleteLegacyBackup:
                "Local encryption keyring backup is incomplete. Restore from your passphrase backup."
            case let .core(message):
                message
            }
        }
    }

    /// Loads the stored keyring for `did`, or returns nil when no keyring exists
    /// locally. Callers that need a new identity must explicitly check for a
    /// remote key backup first and then call `createAndSave`. Throws on corrupt
    /// or partial Keychain state instead of silently replacing it.
    static func load(forDID did: String) throws -> MobileKeyring? {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        if let bundleData = try Keychain.data(service: bundleService, account: trimmed) {
            let bundle: StoredBundle
            do {
                bundle = try JSONDecoder().decode(StoredBundle.self, from: bundleData)
            } catch {
                throw StoreError.corruptedBackup
            }
            guard bundle.version == 1, !bundle.recoveryKey.isEmpty, !bundle.backupJSON.isEmpty else {
                throw StoreError.corruptedBackup
            }
            return try openRecovery(did: trimmed, recoveryKey: bundle.recoveryKey, backupJSON: bundle.backupJSON)
        }

        // One-time migration from legacy two-item layout if present.
        let legacyKey = try Keychain.data(service: legacyRecoveryService, account: trimmed)
        let legacyBackup = try Keychain.data(service: legacyBackupService, account: trimmed)
        switch (legacyKey, legacyBackup) {
        case (nil, nil):
            return nil
        case let (key?, backup?):
            let opened = try openRecovery(did: trimmed, recoveryKey: key, backupJSON: backup)
            let bundle = StoredBundle(version: 1, recoveryKey: key, backupJSON: backup)
            try Keychain.set(try JSONEncoder().encode(bundle), service: bundleService, account: trimmed)
            try? Keychain.delete(service: legacyRecoveryService, account: trimmed)
            try? Keychain.delete(service: legacyBackupService, account: trimmed)
            return opened
        default:
            throw StoreError.incompleteLegacyBackup
        }
    }

    /// Generates a fresh keyring and persists it atomically for `did`.
    static func createAndSave(forDID did: String) throws -> MobileKeyring {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        var error: NSError?
        guard let created = MobileGenerateKeyring(&error) else {
            throw StoreError.core(error?.localizedDescription ?? "Could not generate encryption keyring.")
        }
        try save(created, forDID: trimmed)
        return created
    }

    /// Returns the recovery-key-sealed backup JSON stored alongside the local
    /// keyring bundle, or nil when no local bundle exists.
    static func sealedBackupJSON(forDID did: String) throws -> Data? {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }
        // Run load first so legacy bundles migrate and corruption is surfaced
        // rather than reading an unvalidated partial record.
        _ = try load(forDID: trimmed)
        guard let data = try Keychain.data(service: bundleService, account: trimmed) else {
            return nil
        }
        let bundle: StoredBundle
        do {
            bundle = try JSONDecoder().decode(StoredBundle.self, from: data)
        } catch {
            throw StoreError.corruptedBackup
        }
        guard bundle.version == 1, !bundle.backupJSON.isEmpty else {
            throw StoreError.corruptedBackup
        }
        return bundle.backupJSON
    }

    /// Seals `keyring` with a fresh recovery key and writes both halves
    /// atomically as a single Keychain item for `did`.
    static func save(_ keyring: MobileKeyring, forDID did: String) throws {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        let sealed = try keyring.sealBackup(withRecovery: trimmed)
        guard let backupJSON = sealed.backupJSON, let recoveryKey = sealed.recoveryKey else {
            throw StoreError.core("Core returned an empty keyring backup.")
        }
        let bundle = StoredBundle(version: 1, recoveryKey: recoveryKey, backupJSON: backupJSON)
        let encoded = try JSONEncoder().encode(bundle)
        try Keychain.set(encoded, service: bundleService, account: trimmed)
    }

    /// Restores a keyring from a passphrase-protected backup JSON and atomically
    /// replaces the local Keychain bundle for `did`.
    static func restore(forDID did: String, passphrase: String, backupJSON: Data) throws -> MobileKeyring {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        var error: NSError?
        guard let opened = MobileOpenKeyringWithPassphrase(trimmed, passphrase, backupJSON, &error) else {
            throw StoreError.core(error?.localizedDescription ?? "Could not decrypt keyring backup.")
        }
        try save(opened, forDID: trimmed)
        return opened
    }

    /// Produces a passphrase-protected backup record JSON for `did` using the
    /// core's Argon2id backup format.
    static func sealPassphraseBackup(forDID did: String, passphrase: String) throws -> Data {
        guard let keyring = try load(forDID: did) else {
            throw StoreError.core("No local encryption keyring found for this account.")
        }
        return try keyring.sealBackup(withPassphrase: did, passphrase: passphrase)
    }

    static func delete(forDID did: String) throws {
        try Keychain.delete(service: bundleService, account: did)
        try Keychain.delete(service: legacyRecoveryService, account: did)
        try Keychain.delete(service: legacyBackupService, account: did)
    }

    private static func openRecovery(did: String, recoveryKey: Data, backupJSON: Data) throws -> MobileKeyring {
        var error: NSError?
        guard let opened = MobileOpenKeyringWithRecovery(did, recoveryKey, backupJSON, &error) else {
            throw StoreError.core(error?.localizedDescription ?? "Could not unlock local encryption keyring.")
        }
        return opened
    }
}
