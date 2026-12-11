import XCTest

final class DownloadDestinationHandlerTests: XCTestCase {
    func testChosenDestinationIsDeliveredOnce() {
        var answers: [URL?] = []
        let chosen = URL(fileURLWithPath: "/tmp/logs.txt")
        do {
            let handler = DownloadDestinationHandler { answers.append($0) }
            handler.resolve(chosen)
            handler.resolve(nil)
        }
        XCTAssertEqual(answers.count, 1)
        XCTAssertEqual(answers.first!, chosen)
    }

    func testCancelAndAbandonedPanelEachAnswerOnce() {
        var answers: [URL?] = []
        do {
            let handler = DownloadDestinationHandler { answers.append($0) }
            handler.resolve(nil)
        }
        do {
            _ = DownloadDestinationHandler { answers.append($0) }
        }
        XCTAssertEqual(answers.count, 2)
        XCTAssertTrue(answers.allSatisfy { $0 == nil })
    }
}
