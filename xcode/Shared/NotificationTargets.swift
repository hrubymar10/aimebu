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
/// page navigates are decided together, and closing the newest window never leaves the older ones unreachable.
@MainActor
final class NotificationTargets {
    private struct Box {
        weak var target: (any NotificationTarget)?
    }
    /// Registration order, so a tie between equally eligible views resolves to the oldest standing one.
    private var boxes: [Box] = []

    /// A view joined: it can take taps once its page has loaded.
    func register(_ target: some NotificationTarget) {
        boxes.removeAll { $0.target == nil || $0.target === target }
        boxes.append(Box(target: target))
    }

    /// A view left: it can no longer take taps.
    func unregister(_ target: some NotificationTarget) {
        boxes.removeAll { $0.target === target || $0.target == nil }
    }

    var all: [any NotificationTarget] { boxes.compactMap(\.target) }

    /// Whether any registered view can take a tap. The shell asks this instead of reading its shared slot, whose
    /// single web view goes away with the newest window while a surviving view stays registered and ready.
    var hasReadyTarget: Bool {
        all.contains { $0.isReady }
    }

    /// The target a tap goes through: the ready view of the key window first, then a ready view of a window on
    /// screen, then any ready view (a miniaturized window's). Nothing ready means the tap waits; windows the
    /// shell does not own, such as panels, never register here.
    func select() -> (any NotificationTarget)? {
        let live = all
        return live.first { $0.isReady && $0.isKeyWindow }
            ?? live.first { $0.isReady && $0.isVisible }
            ?? live.first { $0.isReady }
    }
}
