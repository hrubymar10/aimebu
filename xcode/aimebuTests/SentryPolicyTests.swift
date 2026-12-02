import XCTest

final class SentryPolicyTests: XCTestCase {
    // A DSN that cannot resolve: no test sends an event, and none starts the SDK.
    private let fake = "https://key@localhost.invalid/1"

    func testTheSDKStartsOnlyWithADSNOutsideDebugAfterAllow() {
        XCTAssertTrue(SentryGate.shouldStart(dsn: fake, isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: nil, isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: "", isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: "off", isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: " OFF ", isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: fake, isDebugBuild: true, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldStart(dsn: fake, isDebugBuild: false, consent: nil))
        XCTAssertFalse(SentryGate.shouldStart(dsn: fake, isDebugBuild: false, consent: .denied))
    }

    func testAnUnusableDSNCountsAsNone() {
        XCTAssertNil(SentryGate.dsn(from: "not a url"))
        XCTAssertNil(SentryGate.dsn(from: "ftp://key@host/1"))
        XCTAssertNil(SentryGate.dsn(from: "https:///1"))
        XCTAssertEqual(SentryGate.dsn(from: "  \(fake)  "), fake)
    }

    func testThePromptShowsOnlyWhenReportingIsPossibleAndUnanswered() {
        XCTAssertTrue(SentryGate.shouldPrompt(dsn: fake, isDebugBuild: false, consent: nil))
        XCTAssertFalse(SentryGate.shouldPrompt(dsn: fake, isDebugBuild: false, consent: .allowed))
        XCTAssertFalse(SentryGate.shouldPrompt(dsn: fake, isDebugBuild: false, consent: .denied))
        XCTAssertFalse(SentryGate.shouldPrompt(dsn: fake, isDebugBuild: true, consent: nil))
        XCTAssertFalse(SentryGate.shouldPrompt(dsn: "off", isDebugBuild: false, consent: nil))
        XCTAssertFalse(SentryGate.isAvailable(dsn: nil, isDebugBuild: false))
    }

    func testConsentIsStoredAndChangeable() throws {
        let name = "cz.hrubymar10.aimebu.tests.sentry.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        XCTAssertNil(SentryConsent.load(defaults))
        SentryConsent.save(.allowed, defaults)
        XCTAssertEqual(SentryConsent.load(defaults), .allowed)
        SentryConsent.save(.denied, defaults)
        XCTAssertEqual(SentryConsent.load(defaults), .denied)
        defaults.set("garbage", forKey: SentryConsent.key)
        XCTAssertNil(SentryConsent.load(defaults))
    }

    func testScrubRemovesTheServerAddressInEveryForm() throws {
        let server = try ServerURL.normalize("Studio.Example:9996")
        let text = "GET https://studio.example:9996/api/x failed; host STUDIO.example, studio.example:9996 and https://studio.example:9996"
        let clean = ServerAddressScrub.scrub(text, server: server)
        XCTAssertFalse(clean.lowercased().contains("studio.example"))
        XCTAssertEqual(clean, "GET [server]api/x failed; host [server], [server] and [server]")
        XCTAssertEqual(ServerAddressScrub.scrub("nothing here", server: server), "nothing here")
    }

    func testScrubWithoutAServerChangesNothing() {
        XCTAssertEqual(ServerAddressScrub.scrub("https://studio.example/", server: nil), "https://studio.example/")
        XCTAssertEqual(ServerAddressScrub.needles(for: nil), [])
    }

    func testScrubReachesIntoNestedValues() throws {
        let server = try ServerURL.normalize("http://192.168.1.5:9997")
        let input: [String: Any] = ["url": "http://192.168.1.5:9997/ws", "list": ["a 192.168.1.5", 3], "n": 7, "nested": ["h": "192.168.1.5:9997"]]
        let out = try XCTUnwrap(ServerAddressScrub.scrub(any: input, server: server) as? [String: Any])
        XCTAssertEqual(out["url"] as? String, "[server]ws")
        XCTAssertEqual((out["list"] as? [Any])?.first as? String, "a [server]")
        XCTAssertEqual((out["list"] as? [Any])?.last as? Int, 3)
        XCTAssertEqual(out["n"] as? Int, 7)
        XCTAssertEqual((out["nested"] as? [String: Any])?["h"] as? String, "[server]")
    }
}
