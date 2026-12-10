import XCTest

final class NotificationRouteTests: XCTestCase {
    func testRoomAndMessageBecomeAnInPageNavigation() {
        let route = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"])
        XCTAssertEqual(route?.roomID, "room_ABC")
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

    func testInboxItemOpensTheInboxInsteadOfItsRoom() {
        let route = NotificationRoute(userInfo: ["room": "room_ABC", "inbox": "inb_DEF"])
        XCTAssertEqual(route?.inboxItemID, "inb_DEF")
        XCTAssertEqual(route?.roomID, nil)
        XCTAssertEqual(route?.messageID, nil)
        XCTAssertEqual(route?.javaScript, "window.aimebuNativeOpenInboxItem?.apply(null, [\"inb_DEF\"])")
        XCTAssertEqual(route?.hash, "", "an Inbox item's tap has no room to hash")
    }

    func testInboxItemWithoutARoomStillOpensTheInbox() {
        // A usage alert's notify carries an empty room; the item alone must route.
        let route = NotificationRoute(userInfo: ["room": "", "inbox": "inb_USE"])
        XCTAssertEqual(route?.inboxItemID, "inb_USE")
        XCTAssertEqual(route?.javaScript, "window.aimebuNativeOpenInboxItem?.apply(null, [\"inb_USE\"])")
    }

    func testMalformedInboxItemFallsBackToTheRoom() {
        let fallback = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF", "inbox": "inb X"])
        XCTAssertEqual(fallback?.roomID, "room_ABC")
        XCTAssertEqual(fallback?.messageID, "msg_DEF")
        XCTAssertEqual(fallback?.inboxItemID, nil)
        XCTAssertEqual(fallback?.javaScript, "window.aimebuNativeOpenRoom?.apply(null, [\"room_ABC\",\"msg_DEF\"])")
        // Not an inbox item's shape at all, with no valid room either: no route.
        XCTAssertNil(NotificationRoute(userInfo: ["inbox": "room_ABC", "room": 12]))
        // A valid inbox item routes even when the room value is not a string.
        let noRoom = NotificationRoute(userInfo: ["inbox": "inb_DEF", "room": 12])
        XCTAssertEqual(noRoom?.inboxItemID, "inb_DEF")
    }
}
