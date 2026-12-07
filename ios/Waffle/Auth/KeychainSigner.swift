import CryptoKit
import Foundation
import Security
import WaffleCore

/// Where a DPoP key's private scalar lives (spec/oauth.md §5).
enum DPoPKeyKind: String, Sendable {
    /// A real device: the scalar is generated in and never leaves the Secure
    /// Enclave. `SecItemCopyMatching` can hand back a reference for signing but
    /// there is no exported key material.
    case secureEnclave
    /// No Secure Enclave: the key is a software P-256 key held in the Keychain
    /// as a non-synchronizable, this-device-only key item. Measured on Xcode
    /// 27.2 with the iOS 27.2 simulator on Apple Silicon, the simulator reports
    /// the enclave as available and takes the `.secureEnclave` path too, so this
    /// branch only runs where `SecureEnclave.isAvailable` is false.
    case software
}

/// One P-256 key per login, owned by the Keychain/Enclave and handed to the core
/// as the `MobileDPoPSigner` it signs its DPoP proofs with.
///
/// The key is created as a permanent Keychain key, so the app never holds raw
/// key material and a fresh process can pick the same key up again from its
/// handle (the key id, which is also what the stored session records).
final class KeychainSigner: NSObject, MobileDPoPSignerProtocol, @unchecked Sendable {
    /// A DPoP signature covers SHA-256 over the proof's signing input, so the
    /// core always hands over exactly 32 bytes.
    static let digestLength = 32
    /// Keychain application tag prefix; the key id is the rest of the tag.
    static let tagPrefix = "app.waffle.dpop."

    let keyID: String
    let kind: DPoPKeyKind
    private let key: SecKey
    private let x: Data
    private let y: Data

    private init(keyID: String, kind: DPoPKeyKind, key: SecKey) throws {
        guard let publicKey = SecKeyCopyPublicKey(key),
              let raw = SecKeyCopyExternalRepresentation(publicKey, nil) as Data?
        else {
            throw SignerError.publicKeyUnavailable
        }
        let coordinates = try Self.coordinates(fromX963: raw)
        self.keyID = keyID
        self.kind = kind
        self.key = key
        self.x = coordinates.x
        self.y = coordinates.y
    }

    // MARK: - Lifecycle

    /// Creates a new per-login key and stores it in the Keychain. `kind` is
    /// overridable so the software fallback can be exercised where the enclave
    /// exists; the app always uses the platform default.
    static func create(kind requested: DPoPKeyKind? = nil) throws -> KeychainSigner {
        let keyID = tagPrefix + UUID().uuidString
        let kind = requested ?? (SecureEnclave.isAvailable ? .secureEnclave : .software)

        var privateAttributes: [String: Any] = [
            kSecAttrIsPermanent as String: true,
            kSecAttrApplicationTag as String: tag(of: keyID),
        ]
        // privateKeyUsage on both kinds: signing needs no user presence. Only the
        // enclave makes a key truly non-exportable; a software key can still be
        // read back (measured on the iOS 27.2 simulator, whatever the flags).
        // Every device that runs iOS 18 has a Secure Enclave, so the software
        // path is for simulators without one, never for shipped devices.
        var accessError: Unmanaged<CFError>?
        guard let accessControl = SecAccessControlCreateWithFlags(
            nil,
            kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
            .privateKeyUsage,
            &accessError
        ) else {
            throw SignerError.keyCreationFailed(message: Self.describe(accessError))
        }
        privateAttributes[kSecAttrAccessControl as String] = accessControl

        var attributes: [String: Any] = [
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecAttrKeySizeInBits as String: 256,
            kSecPrivateKeyAttrs as String: privateAttributes,
        ]
        if kind == .secureEnclave {
            attributes[kSecAttrTokenID as String] = kSecAttrTokenIDSecureEnclave
        }

        var error: Unmanaged<CFError>?
        guard let key = SecKeyCreateRandomKey(attributes as CFDictionary, &error) else {
            throw SignerError.keyCreationFailed(message: Self.describe(error))
        }
        return try KeychainSigner(keyID: keyID, kind: kind, key: key)
    }

    /// Reopens the key the Keychain is holding under keyID, or nil if it is gone
    /// (signed out, restored from another device, or wiped).
    static func load(keyID: String) throws -> KeychainSigner? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassKey,
            kSecAttrApplicationTag as String: tag(of: keyID),
            kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
            kSecReturnRef as String: true,
            kSecReturnAttributes as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        switch status {
        case errSecSuccess:
            break
        case errSecItemNotFound:
            return nil
        default:
            throw KeychainError(operation: "read DPoP key", status: status)
        }

        guard let item = item as? [String: Any],
              let reference = item[kSecValueRef as String],
              CFGetTypeID(reference as CFTypeRef) == SecKeyGetTypeID()
        else {
            throw SignerError.publicKeyUnavailable
        }
        let tokenID = item[kSecAttrTokenID as String] as? String
        let kind: DPoPKeyKind = tokenID == (kSecAttrTokenIDSecureEnclave as String) ? .secureEnclave : .software
        return try KeychainSigner(keyID: keyID, kind: kind, key: reference as! SecKey) // type checked above
    }

    /// Destroys the key: after this the abandoned tokens cannot be signed for
    /// (spec/oauth.md §8).
    static func delete(keyID: String) throws {
        let status = SecItemDelete([
            kSecClass as String: kSecClassKey,
            kSecAttrApplicationTag as String: tag(of: keyID),
        ] as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw KeychainError(operation: "delete DPoP key", status: status)
        }
    }

    // MARK: - MobileDPoPSigner

    func publicKeyX() -> Data? {
        x
    }

    func publicKeyY() -> Data? {
        y
    }

    /// Signs a SHA-256 digest exactly as handed over: the algorithm signs the
    /// digest, it does not hash it again. The result is DER, which is what the
    /// core converts to the raw r‖s an atproto DPoP proof needs.
    func sign(_ digest: Data?) throws -> Data {
        guard let digest, digest.count == Self.digestLength else {
            throw SignerError.invalidDigest(length: digest?.count ?? 0)
        }

        var error: Unmanaged<CFError>?
        guard let signature = SecKeyCreateSignature(
            key,
            .ecdsaSignatureDigestX962SHA256,
            digest as CFData,
            &error
        ) as Data? else {
            throw SignerError.signatureFailed(message: Self.describe(error))
        }
        return signature
    }

    // MARK: - Coordinates

    /// Splits the 65-byte uncompressed point `0x04 ‖ x ‖ y` SecKeyCopy returns
    /// into the two 32-byte big-endian coordinates the core's JWK needs.
    static func coordinates(fromX963 raw: Data) throws -> (x: Data, y: Data) {
        guard raw.count == 65, raw.first == 0x04 else {
            throw SignerError.malformedPublicKey(length: raw.count)
        }
        return (raw.subdata(in: 1..<33), raw.subdata(in: 33..<65))
    }

    /// The uncompressed point, the inverse of `coordinates(fromX963:)`.
    static func x963(x: Data, y: Data) -> Data {
        Data([0x04]) + x + y
    }

    private static func tag(of keyID: String) -> Data {
        Data(keyID.utf8)
    }

    private static func describe(_ error: Unmanaged<CFError>?) -> String {
        guard let error else { return "unknown error" }
        return (error.takeRetainedValue() as Error).localizedDescription
    }
}

/// Why a signer could not be used. These reach the sign-in screen as inline
/// status text, never as an alert.
enum SignerError: Error, LocalizedError {
    case keyCreationFailed(message: String)
    case publicKeyUnavailable
    case malformedPublicKey(length: Int)
    case invalidDigest(length: Int)
    case signatureFailed(message: String)

    var errorDescription: String? {
        switch self {
        case let .keyCreationFailed(message):
            "Could not create a DPoP key: \(message)"
        case .publicKeyUnavailable:
            "Could not read the DPoP key's public half."
        case let .malformedPublicKey(length):
            "The DPoP public key is not a 65-byte uncompressed P-256 point (\(length) bytes)."
        case let .invalidDigest(length):
            "The core asked for a signature over \(length) bytes, not a 32-byte SHA-256 digest."
        case let .signatureFailed(message):
            "Could not sign the DPoP proof: \(message)"
        }
    }
}
