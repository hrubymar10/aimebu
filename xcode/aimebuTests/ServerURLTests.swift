import XCTest

final class ServerURLTests: XCTestCase {
    func testDefaultsToHTTPSAndLowercasesTheHost() throws {
        XCTAssertEqual(try ServerURL.normalize("Studio.Example:9996").absoluteString, "https://studio.example:9996/")
        XCTAssertEqual(try ServerURL.normalize("  https://Studio.Example:9996  ").absoluteString, "https://studio.example:9996/")
    }

    func testKeepsPlainHTTPAndAPath() throws {
        XCTAssertEqual(try ServerURL.normalize("http://192.168.1.5:9997").absoluteString, "http://192.168.1.5:9997/")
        XCTAssertEqual(try ServerURL.normalize("https://host/aimebu/").absoluteString, "https://host/aimebu/")
    }

    func testStripsNativeAndKeepsOtherQueryItems() throws {
        XCTAssertEqual(try ServerURL.normalize("http://x:9997/?native=ios").absoluteString, "http://x:9997/")
        XCTAssertEqual(try ServerURL.normalize("http://x:9997/?a=1&native=macos&b=2").absoluteString, "http://x:9997/?a=1&b=2")
    }

    func testDropsCredentialsAndFragment() throws {
        XCTAssertEqual(try ServerURL.normalize("https://user:secret@host:9996/#top").absoluteString, "https://host:9996/")
    }

    func testRejectsWhatIsNotAServerAddress() {
        XCTAssertThrowsError(try ServerURL.normalize("   ")) { XCTAssertEqual($0 as? ServerURL.Failure, .empty) }
        XCTAssertThrowsError(try ServerURL.normalize("ftp://host")) { XCTAssertEqual($0 as? ServerURL.Failure, .unsupportedScheme("ftp")) }
        XCTAssertThrowsError(try ServerURL.normalize("https://")) { XCTAssertEqual($0 as? ServerURL.Failure, .noHost) }
    }

    func testNativeURLReplacesAnyNativeItem() throws {
        let base = try ServerURL.normalize("https://host:9996")
        XCTAssertEqual(ServerURL.nativeURL(base, platform: "ipados").absoluteString, "https://host:9996/?native=ipados")
        let dirty = URL(string: "https://host:9996/?native=ios&a=1")!
        XCTAssertEqual(ServerURL.nativeURL(dirty, platform: "macos").absoluteString, "https://host:9996/?a=1&native=macos")
    }

    func testStatusURLIsTheUnauthenticatedSetupEndpoint() throws {
        XCTAssertEqual(ServerURL.statusURL(try ServerURL.normalize("https://host:9996"))?.absoluteString, "https://host:9996/api/setup/status")
        XCTAssertEqual(ServerURL.statusURL(try ServerURL.normalize("https://host/aimebu/?a=1"))?.absoluteString, "https://host/aimebu/api/setup/status")
    }

    func testPinKeyIsTheLowercasedHost() {
        XCTAssertEqual(ServerURL.pinKey(URL(string: "https://Host.Example:9996/")!), "host.example")
    }

    func testSoundChoice() {
        XCTAssertEqual(SoundPlayer.resourceName(for: "builtin:knock"), "knock")
        XCTAssertEqual(SoundPlayer.resourceName(for: "user:abc"), "chime")
        XCTAssertEqual(SoundPlayer.resourceName(for: nil), "chime")
        XCTAssertEqual(SoundPlayer.level(for: 35), 0.35, accuracy: 0.0001)
        XCTAssertEqual(SoundPlayer.level(for: 400), 1)
    }
}
