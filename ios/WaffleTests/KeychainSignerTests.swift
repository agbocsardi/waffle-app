import CryptoKit
import Foundation
import Security
import Testing
@testable import Waffle

/// The DPoP signer the core calls back into: coordinates, prehashed signing and
/// DER output (spec/oauth.md §5).
@Suite(.serialized)
struct KeychainSignerTests {
    /// Measured on Xcode 27.2 with the iOS 27.2 simulator on Apple Silicon:
    /// `SecureEnclave.isAvailable` is true there and enclave-backed keys are
    /// created and sign, so the simulator exercises the same path a device does.
    @Test func theDefaultKeyKindFollowsThePlatform() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        #expect(signer.kind == (SecureEnclave.isAvailable ? .secureEnclave : .software))
    }

    /// The fallback for a platform without an enclave: a software key in the
    /// Keychain, with the same coordinates and signature behaviour.
    @Test func softwareKeysSignTheSameWay() throws {
        let signer = try KeychainSigner.create(kind: .software)
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        #expect(signer.kind == .software)
        #expect(try #require(signer.publicKeyX()).count == 32)
        #expect(try #require(signer.publicKeyY()).count == 32)

        let digest = Data((0..<32).map { _ in UInt8.random(in: 0...255) })
        let der = try signer.sign(digest)
        let x = try #require(signer.publicKeyX())
        let y = try #require(signer.publicKeyY())
        let publicKey = try P256.Signing.PublicKey(x963Representation: KeychainSigner.x963(x: x, y: y))
        var error: Unmanaged<CFError>?
        let secKey = try #require(
            SecKeyCreateWithData(
                publicKey.x963Representation as CFData,
                [
                    kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
                    kSecAttrKeyClass as String: kSecAttrKeyClassPublic,
                ] as CFDictionary,
                &error
            )
        )
        #expect(SecKeyVerifySignature(secKey, .ecdsaSignatureDigestX962SHA256, digest as CFData, der as CFData, &error))
    }

    @Test func coordinatesAreThirtyTwoBytes() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        let x = try #require(signer.publicKeyX())
        let y = try #require(signer.publicKeyY())
        #expect(x.count == 32)
        #expect(y.count == 32)

        // The halves are the key's own uncompressed point: CryptoKit parses
        // 0x04 ‖ x ‖ y and hands the same bytes back.
        let publicKey = try P256.Signing.PublicKey(
            x963Representation: KeychainSigner.x963(x: x, y: y)
        )
        #expect(publicKey.x963Representation == KeychainSigner.x963(x: x, y: y))
    }

    /// The core hands over SHA-256 over the proof input, so the signer must sign
    /// that digest itself and not hash it again. CryptoKit has no way to build a
    /// `Digest` from arbitrary bytes, so the digest here is a real SHA-256 whose
    /// `Digest` value CryptoKit can verify against; the random-digest test below
    /// covers the arbitrary case with SecKey.
    @Test func derSignatureOverDigestVerifiesWithCryptoKit() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        let message = Data((0..<64).map { _ in UInt8.random(in: 0...255) })
        let digest = SHA256.hash(data: message)

        let der = try signer.sign(Data(digest))
        let signature = try P256.Signing.ECDSASignature(derRepresentation: der)
        let x = try #require(signer.publicKeyX())
        let y = try #require(signer.publicKeyY())
        let publicKey = try P256.Signing.PublicKey(
            x963Representation: KeychainSigner.x963(x: x, y: y)
        )
        #expect(publicKey.isValidSignature(signature, for: digest))
    }

    /// The same check over arbitrary 32 random bytes, verified with the security
    /// framework's digest-verification algorithm.
    @Test func derSignatureOverRandomDigestVerifiesWithSecKey() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        let digest = Data((0..<32).map { _ in UInt8.random(in: 0...255) })
        let der = try signer.sign(digest)

        let x = try #require(signer.publicKeyX())
        let y = try #require(signer.publicKeyY())
        var error: Unmanaged<CFError>?
        let publicKey = try #require(
            SecKeyCreateWithData(
                KeychainSigner.x963(x: x, y: y) as CFData,
                [
                    kSecAttrKeyType as String: kSecAttrKeyTypeECSECPrimeRandom,
                    kSecAttrKeyClass as String: kSecAttrKeyClassPublic,
                ] as CFDictionary,
                &error
            )
        )
        #expect(
            SecKeyVerifySignature(
                publicKey,
                .ecdsaSignatureDigestX962SHA256,
                digest as CFData,
                der as CFData,
                &error
            ),
            "the DER signature does not cover the digest as a prehashed input"
        )
    }

    @Test func aStoredKeySignsAgain() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        let reloaded = try #require(try KeychainSigner.load(keyID: signer.keyID))
        #expect(reloaded.kind == signer.kind)
        #expect(reloaded.publicKeyX() == signer.publicKeyX())
        #expect(reloaded.publicKeyY() == signer.publicKeyY())
        #expect(try !reloaded.sign(Data(repeating: 7, count: 32)).isEmpty)
    }

    @Test func deletingAKeyRemovesIt() throws {
        let signer = try KeychainSigner.create()
        try KeychainSigner.delete(keyID: signer.keyID)
        #expect(try KeychainSigner.load(keyID: signer.keyID) == nil)
        // Deleting twice is fine: sign-out runs it on every path.
        try KeychainSigner.delete(keyID: signer.keyID)
    }

    @Test func rejectsNonDigests() throws {
        let signer = try KeychainSigner.create()
        defer { try? KeychainSigner.delete(keyID: signer.keyID) }

        #expect(throws: SignerError.self) { try signer.sign(nil) }
        #expect(throws: SignerError.self) { try signer.sign(Data(repeating: 0, count: 31)) }
    }

    @Test func coordinateEncodingIsStrict() throws {
        let x = Data(repeating: 0xAA, count: 32)
        let y = Data(repeating: 0xBB, count: 32)
        let point = KeychainSigner.x963(x: x, y: y)
        #expect(point.count == 65)
        #expect(point.first == 0x04)

        let split = try KeychainSigner.coordinates(fromX963: point)
        #expect(split.x == x)
        #expect(split.y == y)

        // A compressed point, a short point and a stray prefix are all refused
        // rather than silently truncated.
        #expect(throws: SignerError.self) {
            try KeychainSigner.coordinates(fromX963: Data([0x02]) + x)
        }
        #expect(throws: SignerError.self) {
            try KeychainSigner.coordinates(fromX963: Data([0x04]) + x + y.prefix(31))
        }
        #expect(throws: SignerError.self) {
            try KeychainSigner.coordinates(fromX963: Data([0x05]) + x + y)
        }
    }
}
