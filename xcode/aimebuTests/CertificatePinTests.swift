import XCTest

final class CertificatePinTests: XCTestCase {
    private let first = "AA:BB:CC"
    private let second = "11:22:33"

    func testFingerprintIsSHA256InColonHex() {
        XCTAssertEqual(CertificateFingerprint.sha256(of: Data()),
                       "E3:B0:C4:42:98:FC:1C:14:9A:FB:F4:C8:99:6F:B9:24:27:AE:41:E4:64:9B:93:4C:A4:95:99:1B:78:52:B8:55")
        XCTAssertEqual(CertificateFingerprint.sha256(of: Data("abc".utf8)),
                       "BA:78:16:BF:8F:01:CF:EA:41:41:40:DE:5D:AE:22:23:B0:03:61:A3:96:17:7A:9C:B4:10:FF:61:F2:00:15:AD")
    }

    func testFirstConnectionAsksForConfirmation() {
        let policy = PinPolicy(store: MemoryPinStore())
        XCTAssertEqual(policy.decide(host: "host", fingerprint: first), .unpinned(fingerprint: first))
    }

    func testMatchAfterPinning() {
        let policy = PinPolicy(store: MemoryPinStore())
        policy.pin(host: "Host", fingerprint: first)
        XCTAssertEqual(policy.decide(host: "host", fingerprint: first), .trusted, "hosts compare case-insensitively")
    }

    func testMismatchIsRefusedWithBothFingerprints() {
        let policy = PinPolicy(store: MemoryPinStore())
        policy.pin(host: "host", fingerprint: first)
        let decision = policy.decide(host: "host", fingerprint: second)
        XCTAssertEqual(decision, .mismatch(expected: first, actual: second))
        let message = PinPolicy.message(for: decision, host: "host") ?? ""
        XCTAssertTrue(message.contains(first) && message.contains(second) && message.contains("reset the pin"))
    }

    func testResetForgetsOnlyThatHost() {
        let policy = PinPolicy(store: MemoryPinStore())
        policy.pin(host: "a", fingerprint: first)
        policy.pin(host: "b", fingerprint: second)
        policy.reset(host: "a")
        XCTAssertEqual(policy.decide(host: "a", fingerprint: second), .unpinned(fingerprint: second))
        XCTAssertEqual(policy.decide(host: "b", fingerprint: second), .trusted)
        XCTAssertNil(policy.pinned(host: "a"))
    }

    func testPinsArePerHost() {
        let policy = PinPolicy(store: MemoryPinStore())
        policy.pin(host: "a", fingerprint: first)
        XCTAssertEqual(policy.decide(host: "b", fingerprint: first), .unpinned(fingerprint: first))
    }

    /// The real Keychain can raise a system prompt under an ad-hoc signed app and block a run, so this runs only on request:
    /// AIMEBU_KEYCHAIN_TESTS=1.
    func testKeychainStoreRoundTrip() throws {
        try XCTSkipUnless(ProcessInfo.processInfo.environment["AIMEBU_KEYCHAIN_TESTS"] == "1", "set AIMEBU_KEYCHAIN_TESTS=1 to touch the real Keychain")
        let store = KeychainPinStore(service: "cz.hrubymar10.aimebu.tests.\(UUID().uuidString)")
        defer { store.remove(host: "host") }
        XCTAssertNil(store.fingerprint(for: "host"))
        store.save(first, for: "host")
        XCTAssertEqual(store.fingerprint(for: "host"), first)
        store.save(second, for: "host")
        XCTAssertEqual(store.fingerprint(for: "host"), second)
        store.remove(host: "host")
        XCTAssertNil(store.fingerprint(for: "host"))
    }
}
