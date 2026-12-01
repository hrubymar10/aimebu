import XCTest

final class TrustDecisionTests: XCTestCase {
    private let first = "AA:BB:CC"
    private let second = "11:22:33"

    func testSystemTrustedWithoutPinConnectsWithoutPrompt() {
        XCTAssertEqual(decideTrust(systemTrusted: true, pinned: nil, fingerprint: first), .accept)
    }

    func testUntrustedWithoutPinAsksToPin() {
        XCTAssertEqual(decideTrust(systemTrusted: false, pinned: nil, fingerprint: first), .askToPin(fingerprint: first))
    }

    func testPinnedAndMatchingIsAcceptedWhetherOrNotTheSystemTrusts() {
        XCTAssertEqual(decideTrust(systemTrusted: false, pinned: first, fingerprint: first), .acceptPinned)
        XCTAssertEqual(decideTrust(systemTrusted: true, pinned: first, fingerprint: first), .acceptPinned)
    }

    func testPinnedAndMismatchingIsRefusedWhetherOrNotTheSystemTrusts() {
        XCTAssertEqual(decideTrust(systemTrusted: false, pinned: first, fingerprint: second), .refuse(expected: first, actual: second))
        XCTAssertEqual(decideTrust(systemTrusted: true, pinned: first, fingerprint: second), .refuse(expected: first, actual: second),
                       "a pin stays authoritative: a certificate the system trusts does not replace it")
    }

    func testEveryCombination() {
        for systemTrusted in [true, false] {
            for pinned in [nil, first, second] as [String?] {
                for fingerprint in [first, second] {
                    let decision = decideTrust(systemTrusted: systemTrusted, pinned: pinned, fingerprint: fingerprint)
                    switch (pinned, systemTrusted) {
                    case (nil, true): XCTAssertEqual(decision, .accept)
                    case (nil, false): XCTAssertEqual(decision, .askToPin(fingerprint: fingerprint))
                    case (let pin?, _) where pin == fingerprint: XCTAssertEqual(decision, .acceptPinned)
                    case (let pin?, _): XCTAssertEqual(decision, .refuse(expected: pin, actual: fingerprint))
                    }
                }
            }
        }
    }

    func testTheWordsOfThePinPolicy() {
        XCTAssertEqual(TrustDecision.accept.pinDecision, .trusted)
        XCTAssertEqual(TrustDecision.acceptPinned.pinDecision, .trusted)
        XCTAssertEqual(TrustDecision.askToPin(fingerprint: first).pinDecision, .unpinned(fingerprint: first))
        XCTAssertEqual(TrustDecision.refuse(expected: first, actual: second).pinDecision, .mismatch(expected: first, actual: second))
    }

    /// The pin policy's own store lookup feeds the decision: a stored pin is found case-insensitively and wins over the system.
    func testThePolicyStoreFeedsTheDecision() {
        let policy = PinPolicy(store: MemoryPinStore())
        XCTAssertEqual(decideTrust(systemTrusted: true, pinned: policy.pinned(host: "Host"), fingerprint: second), .accept)
        policy.pin(host: "Host", fingerprint: first)
        XCTAssertEqual(decideTrust(systemTrusted: true, pinned: policy.pinned(host: "host"), fingerprint: second), .refuse(expected: first, actual: second))
    }
}
