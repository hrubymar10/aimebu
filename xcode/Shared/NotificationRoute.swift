import Foundation

/// A notification target, independent of WebKit and UserNotifications so both targets can compile and test it.
struct NotificationRoute: Equatable {
    let roomID: String
    let messageID: String?

    init?(userInfo: [AnyHashable: Any]) {
        guard let room = userInfo["room"] as? String, room.hasPrefix("room_"), room.count > 5,
              !room.contains(where: { $0.isWhitespace || $0 == "/" || $0 == "#" }) else { return nil }
        roomID = room
        if let message = userInfo["msg_id"] as? String, message.hasPrefix("msg_"), message.count > 4 {
            messageID = message
        } else {
            messageID = nil
        }
    }

    var hash: String { "#" + (roomID.addingPercentEncoding(withAllowedCharacters: .urlFragmentAllowed) ?? roomID) }

    var javaScript: String {
        let arguments: [Any] = [roomID, messageID ?? NSNull()]
        guard let data = try? JSONSerialization.data(withJSONObject: arguments),
              let json = String(data: data, encoding: .utf8) else { return "" }
        return "window.aimebuNativeOpenRoom?.apply(null, \(json))"
    }
}
