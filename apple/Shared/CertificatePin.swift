import CryptoKit
import Foundation
import Security

/// Where pins are kept: one fingerprint per host.
protocol PinStore: AnyObject {
    func fingerprint(for host: String) -> String?
    func save(_ fingerprint: String, for host: String)
    func remove(host: String)
}

enum PinDecision: Equatable {
    /// The host's pin matches the certificate the server showed.
    case trusted
    /// No pin yet: the person must confirm this fingerprint first (trust on first use).
    case unpinned(fingerprint: String)
    /// The server showed another certificate than the pinned one. The connection is refused.
    case mismatch(expected: String, actual: String)
}

/// Trust on first use: the first connection to a host shows the SHA-256 fingerprint of its leaf certificate and, once the person
/// confirms it, pins it. Later connections must show the same certificate.
final class PinPolicy {
    let store: PinStore
    init(store: PinStore) { self.store = store }

    func decide(host: String, fingerprint: String) -> PinDecision {
        let key = host.lowercased()
        guard let pinned = store.fingerprint(for: key) else { return .unpinned(fingerprint: fingerprint) }
        return pinned == fingerprint ? .trusted : .mismatch(expected: pinned, actual: fingerprint)
    }

    func pin(host: String, fingerprint: String) { store.save(fingerprint, for: host.lowercased()) }
    func reset(host: String) { store.remove(host: host.lowercased()) }
    func pinned(host: String) -> String? { store.fingerprint(for: host.lowercased()) }

    /// The words the person reads for a refusal.
    static func message(for decision: PinDecision, host: String) -> String? {
        switch decision {
        case .mismatch(let expected, let actual):
            return "The certificate of \(host) is not the one you trusted. Pinned: \(expected). Presented: \(actual). The connection was refused. If you changed the server's certificate, reset the pin in Settings."
        case .unpinned:
            return "The certificate of \(host) has not been trusted yet."
        case .trusted:
            return nil
        }
    }
}

enum CertificateFingerprint {
    /// SHA-256 of the certificate's DER bytes, as upper-case hex pairs separated by colons.
    static func sha256(of der: Data) -> String {
        SHA256.hash(data: der).map { String(format: "%02X", $0) }.joined(separator: ":")
    }

    /// The fingerprint of the leaf (first) certificate of a server trust.
    static func leaf(of trust: SecTrust) -> String? {
        guard let chain = SecTrustCopyCertificateChain(trust) as? [SecCertificate], let leaf = chain.first else { return nil }
        return sha256(of: SecCertificateCopyData(leaf) as Data)
    }
}

/// What a server-trust challenge turns into under a pin policy.
struct TrustAnswer {
    let disposition: URLSession.AuthChallengeDisposition
    let credential: URLCredential?
    /// Nil when the challenge was not a server-trust one.
    let decision: PinDecision?
    let host: String
}

extension PinPolicy {
    /// A certificate the pin matches is accepted even though the system does not trust it (aimebu serves the certificate its operator
    /// supplies: docs/tls.md, cmd/aimebu/tls.go:63); any other is refused.
    func answer(_ challenge: URLAuthenticationChallenge) -> TrustAnswer {
        let space = challenge.protectionSpace
        guard space.authenticationMethod == NSURLAuthenticationMethodServerTrust, let trust = space.serverTrust else {
            return TrustAnswer(disposition: .performDefaultHandling, credential: nil, decision: nil, host: space.host)
        }
        guard let fingerprint = CertificateFingerprint.leaf(of: trust) else {
            return TrustAnswer(disposition: .cancelAuthenticationChallenge, credential: nil, decision: nil, host: space.host)
        }
        let decision = decide(host: space.host, fingerprint: fingerprint)
        if decision == .trusted {
            return TrustAnswer(disposition: .useCredential, credential: URLCredential(trust: trust), decision: decision, host: space.host)
        }
        return TrustAnswer(disposition: .cancelAuthenticationChallenge, credential: nil, decision: decision, host: space.host)
    }
}

/// Pins in the Keychain, one generic-password item per host.
final class KeychainPinStore: PinStore {
    private let service: String
    init(service: String = "cz.hrubymar10.aimebu.pins") { self.service = service }

    private func query(_ host: String) -> [String: Any] {
        [kSecClass as String: kSecClassGenericPassword, kSecAttrService as String: service, kSecAttrAccount as String: host]
    }

    func fingerprint(for host: String) -> String? {
        var q = query(host)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        guard SecItemCopyMatching(q as CFDictionary, &out) == errSecSuccess, let data = out as? Data else { return nil }
        return String(data: data, encoding: .utf8)
    }

    func save(_ fingerprint: String, for host: String) {
        let data = Data(fingerprint.utf8)
        let update = SecItemUpdate(query(host) as CFDictionary, [kSecValueData as String: data] as CFDictionary)
        if update == errSecItemNotFound {
            var add = query(host)
            add[kSecValueData as String] = data
            #if os(iOS)
            add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            #endif
            SecItemAdd(add as CFDictionary, nil)
        }
    }

    func remove(host: String) { SecItemDelete(query(host) as CFDictionary) }
}

/// A store in memory, for tests.
final class MemoryPinStore: PinStore {
    private var pins: [String: String] = [:]
    func fingerprint(for host: String) -> String? { pins[host] }
    func save(_ fingerprint: String, for host: String) { pins[host] = fingerprint }
    func remove(host: String) { pins[host] = nil }
}
