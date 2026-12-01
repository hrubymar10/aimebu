import Foundation

enum PreflightResult: Equatable {
    case ok
    /// First connection to this host over https, with a certificate the system does not trust: the person confirms this fingerprint, then it is pinned.
    case needsConfirmation(fingerprint: String)
    case mismatch(expected: String, actual: String)
    case failed(String)
}

/// Asks the server one unauthenticated question (`GET /api/setup/status`) to see that an aimebu answers there and, over https, which
/// certificate it shows. `PinPolicy.answer` decides about the certificate (a certificate the system trusts passes with no prompt); nothing is sent but the request line and headers.
final class ServerPreflight: NSObject, URLSessionDelegate, @unchecked Sendable {
    private let policy: PinPolicy
    private let lock = NSLock()
    private var tlsDecision: PinDecision?

    init(policy: PinPolicy) { self.policy = policy }

    func run(base: URL) async -> PreflightResult {
        guard let url = ServerURL.statusURL(base) else { return .failed(ServerURL.Failure.malformed.localizedDescription) }
        var request = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 10)
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        let session = URLSession(configuration: .ephemeral, delegate: self, delegateQueue: nil)
        defer { session.invalidateAndCancel() }
        do {
            let (data, response) = try await session.data(for: request)
            guard let http = response as? HTTPURLResponse else { return .failed("The server did not answer with HTTP.") }
            if http.statusCode == 421 {
                return .failed("The server does not accept this host name. Reach it by IP address, or list the name in AIMEBU_ALLOWED_HOSTS on the server.")
            }
            guard http.statusCode == 200, let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any], object["open"] != nil else {
                return .failed("That address answered, but it does not look like an aimebu server (HTTP \(http.statusCode)).")
            }
            return .ok
        } catch {
            switch recordedDecision() {
            case .unpinned(let fingerprint)?: return .needsConfirmation(fingerprint: fingerprint)
            case .mismatch(let expected, let actual)?: return .mismatch(expected: expected, actual: actual)
            default: return .failed(error.localizedDescription)
            }
        }
    }

    // The lock is taken in these synchronous helpers only: it may not be held across an await.
    private func record(_ decision: PinDecision) { lock.lock(); tlsDecision = decision; lock.unlock() }
    private func recordedDecision() -> PinDecision? { lock.lock(); defer { lock.unlock() }; return tlsDecision }

    func urlSession(_ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
                    completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        let answer = policy.answer(challenge)
        if let decision = answer.decision, decision != .trusted {
            record(decision)
        }
        completionHandler(answer.disposition, answer.credential)
    }
}
