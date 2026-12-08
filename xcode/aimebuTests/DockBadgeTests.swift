import XCTest

final class DockBadgeTests: XCTestCase {
    func testCountsAboveZeroSetTheLabel() {
        XCTAssertEqual(DockBadge.label(for: 1), "1")
        XCTAssertEqual(DockBadge.label(for: 42), "42")
    }

    func testZeroNullAndNegativeClear() {
        XCTAssertNil(DockBadge.label(for: 0))
        XCTAssertNil(DockBadge.label(for: nil), "a signed-out page sends no count and clears")
        XCTAssertNil(DockBadge.label(for: -3))
    }
}
