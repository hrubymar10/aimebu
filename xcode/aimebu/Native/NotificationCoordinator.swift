import Foundation
import UserNotifications
#if os(macOS)
import AppKit
#endif

/// What the page's `notify` message carries.
struct NotificationPayload {
    let title: String
    let body: String
    let threadID: String?
    let userInfo: [String: String]
    let tag: String?

    init(dictionary: [String: Any]) {
        title = (dictionary["title"] as? String) ?? "aimebu"
        body = (dictionary["body"] as? String) ?? ""
        threadID = dictionary["room"] as? String
        tag = dictionary["tag"] as? String
        var info: [String: String] = [:]
        if let room = dictionary["room"] as? String { info["room"] = room }
        if let message = dictionary["msg_id"] as? String { info["msg_id"] = message }
        // The Inbox item a tap opens the Inbox on (inb_…): it wins over the room, whose card an inbox item may not have.
        if let inbox = dictionary["inbox"] as? String { info["inbox"] = inbox }
        userInfo = info
    }
}

/// Local notifications only (no APNs): the page tells the app when something needs the person, and the app shows it, in the
/// foreground too. While the app is suspended on iOS the page's connection is closed and nothing arrives (docs/apple.md).
final class NotificationCoordinator: NSObject, UNUserNotificationCenterDelegate {
    static let shared = NotificationCoordinator()
    @MainActor private weak var model: AppModel?
    @MainActor private var pendingRoute: NotificationRoute?

    @MainActor func attach(model: AppModel) {
        self.model = model
        if let pendingRoute { self.pendingRoute = nil; model.openNotification(pendingRoute) }
    }

    func install() {
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        center.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
    }

    func show(_ payload: NotificationPayload) {
        let content = UNMutableNotificationContent()
        content.title = payload.title
        content.body = payload.body
        // The page plays the chosen sound through the `sound` message; the system sound would play it twice.
        content.sound = nil
        content.userInfo = payload.userInfo
        if let thread = payload.threadID { content.threadIdentifier = thread }
        // A tag replaces the earlier note of the same thing, as the browser's `tag` does.
        let identifier = payload.tag ?? UUID().uuidString
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: identifier, content: content, trigger: nil))
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .list])
    }

    func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                withCompletionHandler completionHandler: @escaping () -> Void) {
        let route = NotificationRoute(userInfo: response.notification.request.content.userInfo)
        Task { @MainActor in
            // The app comes forward here; the window that takes the tap is fronted by the delivery itself, which
            // resolves the window and the view whose page navigates as one pair.
            #if os(macOS)
            NSApp.activate(ignoringOtherApps: true)
            #endif
            if let route {
                if let model { model.openNotification(route) }
                else { pendingRoute = route }
            }
            completionHandler()
        }
    }
}
