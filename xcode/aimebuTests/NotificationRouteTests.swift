import XCTest

final class NotificationRouteTests: XCTestCase {
    func testRoomAndMessageBecomeAnInPageNavigation() {
        let route = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"])
        XCTAssertEqual(route?.hash, "#room_ABC")
        XCTAssertEqual(route?.messageID, "msg_DEF")
        XCTAssertEqual(route?.javaScript, "window.aimebuNativeOpenRoom?.apply(null, [\"room_ABC\",\"msg_DEF\"])")
    }

    func testRoomWithoutMessageAndInvalidTargets() {
        XCTAssertEqual(NotificationRoute(userInfo: ["room": "room_ABC"])?.messageID, nil)
        XCTAssertNil(NotificationRoute(userInfo: [:]))
        XCTAssertNil(NotificationRoute(userInfo: ["room": "room_../../other"]))
        XCTAssertNil(NotificationRoute(userInfo: ["room": 12]))
    }
}
