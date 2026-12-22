import XCTest

/// What a delivered notification response does, driven through a recorded delegate: only the person's tap
/// activates the app and opens its target, a dismissal or an unknown action completes without touching the app's
/// state, and every response is completed exactly once.
@MainActor
final class NotificationActionTests: XCTestCase {
    private final class RecordingDelegate: NotificationResponseDelegate {
        private(set) var activations = 0
        private(set) var routes: [NotificationRoute] = []
        func activateForNotificationTap() { activations += 1 }
        func openNotification(_ route: NotificationRoute) { routes.append(route) }
    }

    private func routerWithDelegate() -> (NotificationResponseRouter, RecordingDelegate) {
        let delegate = RecordingDelegate()
        let router = NotificationResponseRouter()
        router.delegate = delegate
        return (router, delegate)
    }

    func testDismissDoesNotActivateOrRoute() {
        let (router, delegate) = routerWithDelegate()
        var completions = 0
        router.handle(actionIdentifier: NotificationResponseRouter.dismissAction,
                      userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"]) { completions += 1 }
        XCTAssertEqual(delegate.activations, 0, "a dismissal activates nothing")
        XCTAssertTrue(delegate.routes.isEmpty, "a dismissal routes nothing")
        XCTAssertEqual(completions, 1, "the response is completed exactly once")
    }

    func testUnknownActionIsIgnored() {
        let (router, delegate) = routerWithDelegate()
        var completions = 0
        router.handle(actionIdentifier: "com.apple.some.other.action",
                      userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"]) { completions += 1 }
        XCTAssertEqual(delegate.activations, 0, "an unknown action activates nothing")
        XCTAssertTrue(delegate.routes.isEmpty, "an unknown action routes nothing")
        XCTAssertEqual(completions, 1, "the response is completed exactly once")
    }

    func testDefaultTapRoutesAndCompletesOnce() {
        // Regression guard, green on the test commit by design: the parent routes a default tap the same way.
        // It pins the shape - one activation, one route, one completion - not a red/green pair.
        let (router, delegate) = routerWithDelegate()
        var completions = 0
        router.handle(actionIdentifier: NotificationResponseRouter.defaultAction,
                      userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"]) { completions += 1 }
        XCTAssertEqual(delegate.activations, 1, "the app comes forward for a tap")
        XCTAssertEqual(delegate.routes.map(\.roomID), ["room_ABC"])
        XCTAssertEqual(delegate.routes.map(\.messageID), ["msg_DEF"])
        XCTAssertEqual(completions, 1, "the response is completed exactly once")
    }

    func testDismissalKeepsAnEarlierPendingTap() async {
        // A tap kept because the page was not ready survives a later dismissal: the dismissal clears nothing.
        // The delegate is wired to a delivery the way the coordinator is, so a routed dismissal would replace
        // the kept tap and the assertions can fail on the parent.
        let shell = PendingShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        let delegate = DeliveryBackedDelegate(delivery: delivery)
        let router = NotificationResponseRouter()
        router.delegate = delegate
        let earlier = NotificationRoute(userInfo: ["room": "room_ONE"])!
        delivery.open(earlier, ready: false)
        XCTAssertEqual(delivery.pendingRoute, earlier)
        router.handle(actionIdentifier: NotificationResponseRouter.dismissAction,
                      userInfo: ["room": "room_TWO", "msg_id": "msg_DEF"]) {}
        // An explicit bounded drain, not a condition wait: the dismissal must complete synchronously, so nothing
        // is ever pending and a condition would never hold. This only gives the main actor a few turns before
        // the assertions read it; the turn count is fixed, so it cannot hide a hang as a silent give-up would.
        for _ in 0..<5 { await Task.yield() }
        XCTAssertEqual(delegate.activations, 0, "a dismissal activates nothing")
        XCTAssertEqual(delivery.pendingRoute, earlier, "the dismissal neither clears the kept tap nor replaces it")
        XCTAssertTrue(shell.scripts.isEmpty, "a dismissal delivers nothing")
    }

    /// The coordinator's shape: it activates for a tap and hands the route to the delivery, which keeps it while
    /// no shell view is ready.
    private final class DeliveryBackedDelegate: NotificationResponseDelegate {
        let delivery: NotificationDelivery
        private(set) var activations = 0
        init(delivery: NotificationDelivery) { self.delivery = delivery }
        func activateForNotificationTap() { activations += 1 }
        func openNotification(_ route: NotificationRoute) { delivery.open(route, ready: true) }
    }
}

/// A shell whose page never loads, so a tap handed to the delivery stays pending. It still records what it is
/// handed, so the tests can assert nothing arrived.
@MainActor
private final class PendingShell: NotificationTarget {
    var isReady: Bool { false }
    var isKeyWindow: Bool { false }
    var isVisible: Bool { false }
    private(set) var scripts: [String] = []
    func activateWindow() {}
    func deliver(_ script: String) async -> Bool {
        scripts.append(script)
        return false
    }
}
