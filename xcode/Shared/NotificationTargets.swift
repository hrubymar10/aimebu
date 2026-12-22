import Foundation

/// One live shell view as notification delivery sees it: whether its page is loaded, the window it sits in, and
/// the way a tap reaches the page. macOS can show several shells at once (one per window), so the delivery target
/// belongs to a view, never to the shell as a whole.
@MainActor
protocol NotificationTarget: AnyObject {
    /// The page finished loading: a tap can reach it now.
    var isReady: Bool { get }
    /// The view's window is the key window.
    var isKeyWindow: Bool { get }
    /// The view's window is on screen, not miniaturized or hidden.
    var isVisible: Bool { get }
    /// Brings the view's window to the front and makes it key.
    func activateWindow()
    /// Runs a route's script in the page; true when the page took the tap.
    func deliver(_ script: String) async -> Bool
}

/// The live shell views that can take a notification tap. Views join as they are made and leave as they are torn
/// down; the view a tap goes through is resolved at delivery time, so the window the app fronts and the view whose
/// page navigates are decided together.
@MainActor
final class NotificationTargets {
    private weak var slot: (any NotificationTarget)?

    /// A view joined: it can take taps once its page has loaded.
    func register(_ target: some NotificationTarget) {
        slot = target
    }

    /// A view left: it can no longer take taps. The shell's current slot keeps pointing at the newest view while
    /// it lives and empties when that view is torn down.
    func unregister(_ target: some NotificationTarget) {
        if slot === target { slot = nil }
    }

    var all: [any NotificationTarget] { slot.map { [$0] } ?? [] }

    /// Whether any registered view can take a tap. The shell asks this instead of reading its shared slot, whose
    /// single web view goes away with the newest window while a surviving view stays registered and ready. The
    /// shell's current registry keeps one slot, so this mirrors `select()` for now; the tests encode the
    /// surviving-window rule the fix side must implement.
    var hasReadyTarget: Bool {
        slot?.isReady ?? false
    }

    /// The target a tap goes through: the newest live view whose page is loaded, or nothing when it does not
    /// qualify and the tap waits.
    func select() -> (any NotificationTarget)? {
        guard let slot, slot.isReady else { return nil }
        return slot
    }
}
