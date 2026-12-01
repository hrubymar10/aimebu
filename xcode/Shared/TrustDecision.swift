import Foundation
import Security

/// What the app does with the certificate a server showed. One decision, taken in one place (`PinPolicy.answer`), for the preflight check
/// and for the web view's challenge handler alike, so they cannot disagree.
enum TrustDecision: Equatable {
    /// The system trusts the certificate and the host has no pin: connect, with no prompt and no pin.
    case accept
    /// The host's pin matches the certificate: connect.
    case acceptPinned
    /// The host is pinned to another certificate: refuse, whether or not the system trusts the one shown.
    case refuse(expected: String, actual: String)
    /// The system does not trust the certificate and the host has no pin yet: the person confirms the fingerprint (trust on first use).
    case askToPin(fingerprint: String)

    /// The same decision in the words of the pin policy, which the preflight result and the refusal message are written in.
    var pinDecision: PinDecision {
        switch self {
        case .accept, .acceptPinned: return .trusted
        case .refuse(let expected, let actual): return .mismatch(expected: expected, actual: actual)
        case .askToPin(let fingerprint): return .unpinned(fingerprint: fingerprint)
        }
    }
}

/// A pin, once there is one, stays authoritative: a pinned host must show exactly the pinned certificate, even when the system would trust
/// a different one (a pin is the person's own, narrower choice, and a certificate issued for the host by some other authority must not
/// replace it silently). Only a host without a pin falls back on the system: a certificate it trusts connects without a prompt, any
/// other goes to the fingerprint prompt. `fingerprint` and `pinned` are in the form `CertificateFingerprint.sha256` writes.
func decideTrust(systemTrusted: Bool, pinned: String?, fingerprint: String) -> TrustDecision {
    if let pinned {
        return pinned == fingerprint ? .acceptPinned : .refuse(expected: pinned, actual: fingerprint)
    }
    return systemTrusted ? .accept : .askToPin(fingerprint: fingerprint)
}

enum SystemTrust {
    /// Whether the system trusts the server trust as it stands: the default policy of the challenge (the host name included), the system's
    /// roots and the certificates the person trusted in the keychain. This is the only impure part of the decision.
    static func evaluate(_ trust: SecTrust) -> Bool {
        SecTrustEvaluateWithError(trust, nil)
    }
}
