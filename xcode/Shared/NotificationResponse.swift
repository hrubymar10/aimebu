import Foundation

/// What a delivered notification response does, independent of UserNotifications so both targets compile and test
/// it: the app comes forward, the tapped target opens (or waits for the page's next load), and the response is
/// completed exactly once. How much of that happens is the response action's decision; the delegate carries the
/// app-facing side.
@MainActor
protocol NotificationResponseDelegate: AnyObject {
    /// The app came forward for a tap.
    func activateForNotificationTap()
    /// Opens the tapped target, or keeps it when the page is not ready yet.
    func openNotification(_ route: NotificationRoute)
}

/// Routes a delivered notification response to its delegate.
final class NotificationResponseRouter {
    /// The system's action identifiers (`UNNotificationDefaultActionIdentifier` and
    /// `UNNotificationDismissActionIdentifier`), spelled out so this file needs no UserNotifications import.
    static let defaultAction = "com.apple.UNNotificationDefaultActionIdentifier"
    static let dismissAction = "com.apple.UNNotificationDismissActionIdentifier"

    weak var delegate: (any NotificationResponseDelegate)?

    /// A response arrived with its action and the notification's payload; the completion runs exactly once, on
    /// every path. Only the default action - the person's tap - activates and routes: a dismissal or an unknown
    /// action is completed without touching the app's state, so clearing or swiping away a notification never
    /// navigates, and a tap an earlier response kept pending stays.
    @MainActor func handle(actionIdentifier: String, userInfo: [AnyHashable: Any], completion: @escaping () -> Void) {
        guard actionIdentifier == Self.defaultAction else {
            completion()
            return
        }
        let route = NotificationRoute(userInfo: userInfo)
        delegate?.activateForNotificationTap()
        if let route { delegate?.openNotification(route) }
        completion()
    }
}
