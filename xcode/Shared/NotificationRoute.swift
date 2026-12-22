import Foundation

/// A notification target, independent of WebKit and UserNotifications so both targets can compile and test it.
/// An Inbox item (the `inbox` key) wins over its room: a pool_change, recovery, usage or delivery item has no card
/// in its room to land on, so its tap opens the Inbox on the item (web/js/inbox-notifications.js); a message
/// notification keeps its room and message. Stored Inbox items use the `inb_` prefix, while synthetic usage alerts
/// are built by the server with `usage_alert_`; both are valid Inbox targets.
struct NotificationRoute: Equatable {
    private static let inboxPrefixes = ["inb_", "usage_alert_"]
    let roomID: String?
    let messageID: String?
    let inboxItemID: String?

    init?(userInfo: [AnyHashable: Any]) {
        if let inbox = userInfo["inbox"] as? String,
           Self.inboxPrefixes.contains(where: { inbox.hasPrefix($0) && inbox.count > $0.count }),
           !inbox.contains(where: { $0.isWhitespace || $0 == "/" || $0 == "#" }) {
            inboxItemID = inbox
            roomID = nil
            messageID = nil
            return
        }
        guard let room = userInfo["room"] as? String, room.hasPrefix("room_"), room.count > 5,
              !room.contains(where: { $0.isWhitespace || $0 == "/" || $0 == "#" }) else { return nil }
        roomID = room
        inboxItemID = nil
        if let message = userInfo["msg_id"] as? String, message.hasPrefix("msg_"), message.count > 4 {
            messageID = message
        } else {
            messageID = nil
        }
    }

    /// The room's URL fragment; an Inbox item's tap has no room to hash.
    var hash: String {
        guard let roomID else { return "" }
        return "#" + (roomID.addingPercentEncoding(withAllowedCharacters: .urlFragmentAllowed) ?? roomID)
    }

    var javaScript: String {
        let hook = inboxItemID == nil ? "window.aimebuNativeOpenRoom" : "window.aimebuNativeOpenInboxItem"
        let arguments: [Any] = inboxItemID.map { [$0] } ?? [roomID ?? "", messageID ?? NSNull()]
        guard let data = try? JSONSerialization.data(withJSONObject: arguments),
              let json = String(data: data, encoding: .utf8) else { return "" }
        // The wrapper answers with a Boolean so the shell knows the tap was taken: true when the hook is a
        // callable function and was invoked, false when the page has no hook (its bridge script has not run).
        // The optional-invocation form answered undefined either way and consumed the tap silently.
        return "typeof \(hook) === 'function' ? (\(hook).apply(null, \(json)), true) : false"
    }
}
