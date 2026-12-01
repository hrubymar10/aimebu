import XCTest

final class DownloadPolicyTests: XCTestCase {
    func testExplicitDownloadsStayInTheApp() {
        XCTAssertEqual(DownloadPolicy.action(isHTTP: false, sameHost: false, newWindow: false, requestedDownload: true), .download)
        XCTAssertEqual(DownloadPolicy.action(isHTTP: true, sameHost: true, newWindow: true, requestedDownload: true), .download)
        XCTAssertEqual(DownloadPolicy.action(isHTTP: true, sameHost: false, newWindow: true, requestedDownload: true), .external)
    }

    func testExternalLinksAndUnrenderableResponses() {
        XCTAssertEqual(DownloadPolicy.action(isHTTP: true, sameHost: false, newWindow: false, requestedDownload: false), .external)
        XCTAssertEqual(DownloadPolicy.action(isHTTP: true, sameHost: true, newWindow: false, requestedDownload: false), .allow)
        XCTAssertEqual(DownloadPolicy.response(canShowMIMEType: false, isMainFrame: true), .download)
        XCTAssertEqual(DownloadPolicy.response(canShowMIMEType: false, isMainFrame: false), .allow)
    }
}
