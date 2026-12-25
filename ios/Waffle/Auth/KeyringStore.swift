import Foundation
import WaffleCore

/// Sendable handle for a Go `MobileKeyring` (which synchronizes all internal
/// access behind an `RWMutex` in `core/mobile/keys.go`).
struct KeyringHandle: @unchecked Sendable {
    let raw: MobileKeyring
}

/// Persists a user's post-quantum `MobileKeyring` locally in the device-only
/// Keychain using the core's recovery-backup APIs (`SealBackupWithRecovery` /
/// `OpenKeyringWithRecovery`). Private key bytes never leave Go in plaintext.
enum KeyringStore {
    static let recoveryService = "app.waffle.keyring.recovery"
    static let backupService = "app.waffle.keyring.backup"

    enum StoreError: Error, LocalizedError {
        case invalidDID
        case incompleteBackup
        case core(String)

        var errorDescription: String? {
            switch self {
            case .invalidDID:
                "Missing account DID for encryption keyring."
            case .incompleteBackup:
                "Local encryption keyring backup is incomplete."
            case let .core(message):
                message
            }
        }
    }

    /// Loads the stored keyring for `did`, or generates and persists a fresh one
    /// on first use. Items are keyed by `did` so accounts never share keys.
    static func loadOrCreate(forDID did: String) throws -> MobileKeyring {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        if let existing = try load(forDID: trimmed) {
            return existing
        }

        var error: NSError?
        guard let created = MobileGenerateKeyring(&error) else {
            throw StoreError.core(error?.localizedDescription ?? "Could not generate encryption keyring.")
        }
        try save(created, forDID: trimmed)
        return created
    }

    /// Loads an existing keyring for `did`, or returns nil when none is stored.
    static func load(forDID did: String) throws -> MobileKeyring? {
        let recoveryKey = try Keychain.data(service: recoveryService, account: did)
        let backupJSON = try Keychain.data(service: backupService, account: did)

        switch (recoveryKey, backupJSON) {
        case (nil, nil):
            return nil
        case let (key?, backup?):
            var error: NSError?
            guard let opened = MobileOpenKeyringWithRecovery(did, key, backup, &error) else {
                throw StoreError.core(error?.localizedDescription ?? "Could not unlock local encryption keyring.")
            }
            return opened
        default:
            throw StoreError.incompleteBackup
        }
    }

    /// Seals `keyring` with a fresh recovery key and stores both halves in the
    /// device-only Keychain for `did`.
    static func save(_ keyring: MobileKeyring, forDID did: String) throws {
        let trimmed = did.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { throw StoreError.invalidDID }

        let sealed = try keyring.sealBackup(withRecovery: trimmed)
        guard let backupJSON = sealed.backupJSON, let recoveryKey = sealed.recoveryKey else {
            throw StoreError.core("Core returned an empty keyring backup.")
        }
        try Keychain.set(backupJSON, service: backupService, account: trimmed)
        try Keychain.set(recoveryKey, service: recoveryService, account: trimmed)
    }

    /// Restores a keyring from a passphrase-protected backup JSON and persists
    /// it locally under a fresh device-only recovery key.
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
        let keyring = try loadOrCreate(forDID: did)
        return try keyring.sealBackup(withPassphrase: did, passphrase: passphrase)
    }

    static func delete(forDID did: String) throws {
        try Keychain.delete(service: recoveryService, account: did)
        try Keychain.delete(service: backupService, account: did)
    }
}
