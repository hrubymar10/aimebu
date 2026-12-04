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
final class PinPolicy: @unchecked Sendable {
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
    /// The system decides first for a host without a pin: a certificate it trusts connects with no prompt and no pin. A pin, once there is
    /// one, stays authoritative and is compared first (see `decideTrust`). A certificate the system does not trust is accepted only when
    /// the pin matches (aimebu serves the certificate its operator supplies: docs/tls.md, cmd/aimebu/tls.go:63); any other is refused,
    /// and the preflight check turns an unpinned one into the fingerprint prompt.
    func answer(_ challenge: URLAuthenticationChallenge) -> TrustAnswer {
        let space = challenge.protectionSpace
        guard space.authenticationMethod == NSURLAuthenticationMethodServerTrust, let trust = space.serverTrust else {
            return TrustAnswer(disposition: .performDefaultHandling, credential: nil, decision: nil, host: space.host)
        }
        guard let fingerprint = CertificateFingerprint.leaf(of: trust) else {
            return TrustAnswer(disposition: .cancelAuthenticationChallenge, credential: nil, decision: nil, host: space.host)
        }
        let decision = decideTrust(systemTrusted: SystemTrust.evaluate(trust), pinned: pinned(host: space.host), fingerprint: fingerprint)
        switch decision {
        case .accept:
            // The system's own handling, as for any site: nothing of the app's is added to a certificate the system trusts.
            return TrustAnswer(disposition: .performDefaultHandling, credential: nil, decision: decision.pinDecision, host: space.host)
        case .acceptPinned:
            return TrustAnswer(disposition: .useCredential, credential: URLCredential(trust: trust), decision: decision.pinDecision, host: space.host)
        case .refuse, .askToPin:
            return TrustAnswer(disposition: .cancelAuthenticationChallenge, credential: nil, decision: decision.pinDecision, host: space.host)
        }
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

/// A store in memory, for tests. It may be called from any thread, as the off-main `PinPolicy` calls do.
final class MemoryPinStore: PinStore, @unchecked Sendable {
    private let lock = NSLock()
    private var pins: [String: String] = [:]
    func fingerprint(for host: String) -> String? { lock.lock(); defer { lock.unlock() }; return pins[host] }
    func save(_ fingerprint: String, for host: String) { lock.lock(); pins[host] = fingerprint; lock.unlock() }
    func remove(host: String) { lock.lock(); pins[host] = nil; lock.unlock() }
}

/// Runs work on a background queue and resumes the caller afterwards. The Keychain can stop a call until the person answers a system
/// prompt for access (macOS asks after a rebuild changes the code signature), so a call from the main thread freezes the window and
/// the web view until then; every Keychain read or write the app makes from its UI goes through here.
enum OffMain {
    static func run<T>(_ work: @escaping @Sendable () -> T) async -> T {
        await withCheckedContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async { continuation.resume(returning: work()) }
        }
    }
}

/// Carries a value that is not declared Sendable (a challenge from WebKit) to the background queue; the value is used there only.
struct UncheckedSendable<T>: @unchecked Sendable {
    let value: T
    init(_ value: T) { self.value = value }
}

extension PinPolicy {
    /// `answer` on a background queue: it reads the pin (Keychain) and evaluates the system trust (which can wait for the network or the
    /// keychain's trust settings). The web view's challenge handler awaits this and calls its completion handler afterwards.
    func answerOffMain(_ challenge: URLAuthenticationChallenge) async -> TrustAnswer {
        let box = UncheckedSendable(challenge)
        return await OffMain.run { self.answer(box.value) }
    }

    func pinnedOffMain(host: String) async -> String? { await OffMain.run { self.pinned(host: host) } }
    func pinOffMain(host: String, fingerprint: String) async { await OffMain.run { self.pin(host: host, fingerprint: fingerprint) } }
    func resetOffMain(host: String) async { await OffMain.run { self.reset(host: host) } }
}
