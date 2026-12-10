import XCTest

final class UpdateCheckTests: XCTestCase {
    func testUpgradeCommandNamesTheFullTap() {
        // The plain cask name makes brew answer "already installed" on a tap install; the command must stay tap-qualified.
        XCTAssertEqual(HomebrewCask.upgradeCommand, "brew update && brew upgrade --cask hrubymar10/tap/aimebu-app")
    }

    func testHomebrewCaskDetectionUsesOnlyInjectedRoots() {
        let roots = ["/test/arm", "/test/intel"]
        var checked: [String] = []
        // The running version arrives as the tag (`v2.0.1`); the checked paths carry the cask's
        // `v`-less directory name.
        XCTAssertTrue(HomebrewCask.installed(roots: roots, version: "v2.0.1") { path in
            checked.append(path)
            return path == "/test/intel/Caskroom/aimebu-app/2.0.1"
        })
        XCTAssertEqual(checked, ["/test/arm/Caskroom/aimebu-app/2.0.1", "/test/intel/Caskroom/aimebu-app/2.0.1"])
        XCTAssertFalse(HomebrewCask.installed(roots: roots, version: "v2.0.1") { _ in false })
    }

    /// A stale cask directory from an older install does not make a different running version
    /// count as cask-installed: the check is the running version's own directory, and the app's
    /// tagged version (`v2.0.1`, the tag as is) is matched against the cask's directory without
    /// the `v`. Build metadata and the plain-Xcode `dev` build never count.
    func testAStaleCaskDirectoryDoesNotCountForADifferentRunningVersion() {
        let roots = ["/test/intel"]
        // The app reports the tag as is (`v2.0.1`); the cask's directory is the tag without `v`.
        XCTAssertTrue(HomebrewCask.installed(roots: roots, version: "v2.0.1") { path in
            path == "/test/intel/Caskroom/aimebu-app/2.0.1"
        })
        XCTAssertFalse(HomebrewCask.installed(roots: roots, version: "v2.0.2") { path in
            path == "/test/intel/Caskroom/aimebu-app/2.0.1"
        })
        // Build metadata (`v2.0.1+3.gabc1234`, an untagged checkout) is no cask directory.
        XCTAssertFalse(HomebrewCask.installed(roots: roots, version: "v2.0.1+3.gabc1234") { _ in true })
        XCTAssertFalse(HomebrewCask.installed(roots: roots, version: "dev") { _ in true })
        XCTAssertFalse(HomebrewCask.installed(roots: roots, version: "") { _ in true })
    }

    private func releaseJSON(_ entries: [(tag: String, draft: Bool)], host: String = "https://github.com/hrubymar10/aimebu/releases/tag/") -> Data {
        let items = entries.map { "{\"tag_name\":\"\($0.tag)\",\"html_url\":\"\(host)\($0.tag)\",\"draft\":\($0.draft),\"prerelease\":true}" }
        return Data("[\(items.joined(separator: ","))]".utf8)
    }

    func testParsesAndRejectsVersions() {
        XCTAssertEqual(SemVer("v2.0.0-alpha.22")?.preRelease, ["alpha", "22"])
        XCTAssertEqual(SemVer("2.1.3+build.5"), SemVer("2.1.3"))
        XCTAssertNil(SemVer("v2.0"))
        XCTAssertNil(SemVer("v2.0.0.1"))
        XCTAssertNil(SemVer("v02.0.0"))
        XCTAssertNil(SemVer("v2.0.0-"))
        XCTAssertNil(SemVer("v2.0.0-alpha..1"))
        XCTAssertNil(SemVer("v2.0.0-01"))
        XCTAssertNil(SemVer("dev"))
        XCTAssertNil(SemVer(""))
    }

    func testPreReleaseOrderingFollowsSemVer() throws {
        // The ordering example of semver.org section 11.
        let ordered = ["1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0"]
        let versions = try ordered.map { try XCTUnwrap(SemVer($0)) }
        for (lower, higher) in zip(versions, versions.dropFirst()) {
            XCTAssertLessThan(lower, higher)
            XCTAssertFalse(higher < lower)
        }
        XCTAssertLessThan(try XCTUnwrap(SemVer("v2.0.0-alpha.9")), try XCTUnwrap(SemVer("v2.0.0-alpha.10")))
        XCTAssertLessThan(try XCTUnwrap(SemVer("v2.0.0-rc.1")), try XCTUnwrap(SemVer("v2.0.0")))
        XCTAssertLessThan(try XCTUnwrap(SemVer("v2.0.9")), try XCTUnwrap(SemVer("v2.1.0")))
        XCTAssertFalse(try XCTUnwrap(SemVer("2.0.0+a")) < (try XCTUnwrap(SemVer("2.0.0+b"))))
    }

    func testChoosesTheHighestV2ReleaseIncludingPreReleases() throws {
        let json = releaseJSON([("v2.0.0-alpha.9", false), ("v2.0.0-alpha.22", false), ("v2.0.0-alpha.10", false), ("v2.0.0-beta.1", false)])
        let offered = try XCTUnwrap(UpdateCheck.offer(current: "v2.0.0-alpha.21", json: json, skipped: []))
        XCTAssertEqual(offered.tag, "v2.0.0-beta.1")
        XCTAssertEqual(offered.pageURL.absoluteString, "https://github.com/hrubymar10/aimebu/releases/tag/v2.0.0-beta.1")
    }

    func testStableReleaseKeepsTheAppOnTheStableChannel() {
        let json = releaseJSON([("v2.1.0-beta.2", false), ("v2.0.1", false), ("v2.0.2", true)])
        XCTAssertEqual(UpdateCheck.offer(current: "v2.0.0", json: json, skipped: [])?.tag, "v2.0.1")
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.1", json: json, skipped: []))
    }

    func testNonV2TagsAndDraftsAreIgnored() throws {
        let json = releaseJSON([("v1.9.0", false), ("v3.0.0", false), ("2.5.0", false), ("nightly", false), ("v2.0.0-alpha.30", true), ("v2.0.0-alpha.23", false)])
        let offered = try XCTUnwrap(UpdateCheck.offer(current: "v2.0.0-alpha.22", json: json, skipped: []))
        XCTAssertEqual(offered.tag, "v2.0.0-alpha.23")
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0-alpha.23", json: json, skipped: []))
    }

    func testNothingNewerOffersNothing() {
        let json = releaseJSON([("v2.0.0-alpha.22", false)])
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0-alpha.22", json: json, skipped: []))
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: json, skipped: []))
        XCTAssertNil(UpdateCheck.offer(current: "dev", json: json, skipped: []))
    }

    func testMalformedAndEmptyListsOfferNothing() {
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: Data("not json".utf8), skipped: []))
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: Data("{\"message\":\"rate limited\"}".utf8), skipped: []))
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: Data(), skipped: []))
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: Data("[]".utf8), skipped: []))
        XCTAssertThrowsError(try UpdateCheck.releases(from: Data("nope".utf8)))
        // Entries missing fields are dropped, the rest still count.
        let mixed = Data("[{\"tag_name\":\"v2.1.0\"},{\"html_url\":\"https://x\"},{\"tag_name\":\"v2.0.5\",\"html_url\":\"https://github.com/r\"}]".utf8)
        XCTAssertEqual(UpdateCheck.offer(current: "v2.0.0", json: mixed, skipped: [])?.tag, "v2.0.5")
    }

    func testAReleasePageThatIsNotHTTPSIsDropped() {
        let json = releaseJSON([("v2.0.1", false)], host: "javascript:alert(1)//")
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: json, skipped: []))
        let file = releaseJSON([("v2.0.1", false)], host: "file:///etc/")
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0", json: file, skipped: []))
    }

    func testASkippedVersionHidesOnlyItself() {
        let json = releaseJSON([("v2.0.0-alpha.23", false), ("v2.0.0-alpha.24", false)])
        XCTAssertNil(UpdateCheck.offer(current: "v2.0.0-alpha.22", json: json, skipped: ["v2.0.0-alpha.24"]))
        XCTAssertEqual(UpdateCheck.offer(current: "v2.0.0-alpha.22", json: json, skipped: ["v2.0.0-alpha.24"], honorSkip: false)?.tag, "v2.0.0-alpha.24")
        XCTAssertEqual(UpdateCheck.offer(current: "v2.0.0-alpha.22", json: json, skipped: ["v2.0.0-alpha.23"])?.tag, "v2.0.0-alpha.24")
    }

    func testSettingsRememberTheToggleAndEachSkippedVersion() throws {
        let name = "cz.hrubymar10.aimebu.tests.update.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let settings = UpdateCheckSettings(defaults: defaults)
        XCTAssertTrue(settings.enabled)
        XCTAssertEqual(settings.skipped, [])
        settings.enabled = false
        settings.skip("v2.0.0-alpha.23")
        settings.skip("v2.0.0-alpha.24")
        settings.skip("v2.0.0-alpha.24")
        XCTAssertFalse(UpdateCheckSettings(defaults: defaults).enabled)
        XCTAssertEqual(UpdateCheckSettings(defaults: defaults).skipped, ["v2.0.0-alpha.23", "v2.0.0-alpha.24"])
    }
}
