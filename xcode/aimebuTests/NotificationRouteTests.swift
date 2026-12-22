import XCTest

final class NotificationRouteTests: XCTestCase {
    func testRoomAndMessageBecomeAnInPageNavigation() {
        let route = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"])
        XCTAssertEqual(route?.roomID, "room_ABC")
        XCTAssertEqual(route?.hash, "#room_ABC")
        XCTAssertEqual(route?.messageID, "msg_DEF")
        XCTAssertEqual(route?.javaScript, "typeof window.aimebuNativeOpenRoom === 'function' ? (window.aimebuNativeOpenRoom.apply(null, [\"room_ABC\",\"msg_DEF\"]), true) : false")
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
        XCTAssertEqual(route?.javaScript, "typeof window.aimebuNativeOpenInboxItem === 'function' ? (window.aimebuNativeOpenInboxItem.apply(null, [\"inb_DEF\"]), true) : false")
        XCTAssertEqual(route?.hash, "", "an Inbox item's tap has no room to hash")
    }

    func testInboxItemWithoutARoomStillOpensTheInbox() {
        // A usage alert's notify carries an empty room; the item alone must route.
        let route = NotificationRoute(userInfo: ["room": "", "inbox": "inb_USE"])
        XCTAssertEqual(route?.inboxItemID, "inb_USE")
        XCTAssertEqual(route?.javaScript, "typeof window.aimebuNativeOpenInboxItem === 'function' ? (window.aimebuNativeOpenInboxItem.apply(null, [\"inb_USE\"]), true) : false")
    }

    func testSyntheticUsageAlertOpensTheInboxWithItsRealID() {
        // The server's alert IDs are stable across guard holds and have the `usage_alert_` prefix; a tap on the
        // notification must open the Inbox on that item, not fail the inbox prefix check and silently drop the tap.
        let id = "usage_alert_0123456789abcdef01234567"
        let route = NotificationRoute(userInfo: ["room": "", "inbox": id])
        XCTAssertEqual(route?.inboxItemID, id)
        XCTAssertEqual(route?.roomID, nil)
        XCTAssertEqual(route?.messageID, nil)
        XCTAssertEqual(route?.hash, "")
        XCTAssertEqual(route?.javaScript, "typeof window.aimebuNativeOpenInboxItem === 'function' ? (window.aimebuNativeOpenInboxItem.apply(null, [\"\(id)\"]), true) : false")
        // A room may also ride along in the notification payload; the Inbox item still wins.
        let withRoom = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF", "inbox": id])
        XCTAssertEqual(withRoom?.inboxItemID, id)
        XCTAssertNil(withRoom?.roomID)
        XCTAssertNil(withRoom?.messageID)
    }

    func testMalformedUsageAlertIDFallsBackOrDrops() {
        // The prefix alone is not an ID: a wrong prefix, empty suffix, separator or whitespace stays rejected.
        for bad in ["usage_alert_", "usage_alert_../x", "usage_alert_a b", "usage_alert_a#b", "xusage_alert_abc"] {
            var info: [AnyHashable: Any] = ["room": "room_ABC", "msg_id": "msg_DEF"]
            info["inbox"] = bad
            let route = NotificationRoute(userInfo: info)
            XCTAssertEqual(route?.roomID, "room_ABC", "malformed inbox target \(bad) falls back to its room")
            XCTAssertEqual(route?.messageID, "msg_DEF")
            XCTAssertNil(route?.inboxItemID)
        }
        XCTAssertNil(NotificationRoute(userInfo: ["inbox": "usage_alert_", "room": 12]))
        XCTAssertNil(NotificationRoute(userInfo: ["inbox": "usage_alert_a/b", "room": 12]))
    }

    func testMalformedInboxItemFallsBackToTheRoom() {
        let fallback = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF", "inbox": "inb X"])
        XCTAssertEqual(fallback?.roomID, "room_ABC")
        XCTAssertEqual(fallback?.messageID, "msg_DEF")
        XCTAssertEqual(fallback?.inboxItemID, nil)
        XCTAssertEqual(fallback?.javaScript, "typeof window.aimebuNativeOpenRoom === 'function' ? (window.aimebuNativeOpenRoom.apply(null, [\"room_ABC\",\"msg_DEF\"]), true) : false")
        // Not an inbox item's shape at all, with no valid room either: no route.
        XCTAssertNil(NotificationRoute(userInfo: ["inbox": "room_ABC", "room": 12]))
        // A valid inbox item routes even when the room value is not a string.
        let noRoom = NotificationRoute(userInfo: ["inbox": "inb_DEF", "room": 12])
        XCTAssertEqual(noRoom?.inboxItemID, "inb_DEF")
    }
}
