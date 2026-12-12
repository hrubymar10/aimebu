import SwiftUI
import XCTest

final class AppCommandTests: XCTestCase {
    func testReloadIsACmdRViewCommand() {
        XCTAssertEqual(AppCommands.reload.title, "Reload")
        XCTAssertEqual(AppCommands.reload.key, "r")
        XCTAssertEqual(AppCommands.reload.modifiers, .command)
    }
}
