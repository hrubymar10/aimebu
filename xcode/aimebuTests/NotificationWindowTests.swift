import XCTest

/// The view a notification tap is delivered through, driven through recorded shell views: the window that is
/// fronted is the one whose page navigates, closing the newest window leaves a surviving one reachable, and a tap
/// with no shell waits for one.
@MainActor
final class NotificationWindowTests: XCTestCase {
    /// A shell view as the delivery sees it: a readiness flag, a key and a visible window, and recorders for
    /// activation and delivery.
    private final class FakeShell: NotificationTarget {
        let name: String
        private(set) var scripts: [String] = []
        private(set) var activations = 0
        var answers: [Bool] = []
        var ready: Bool
        var key = false
        var visible = true

        init(_ name: String, ready: Bool = true) {
            self.name = name
            self.ready = ready
        }
        var isReady: Bool { ready }
        var isKeyWindow: Bool { key }
        var isVisible: Bool { visible }
        func activateWindow() { activations += 1 }
        func deliver(_ script: String) async -> Bool {
            scripts.append(script)
            return answers.isEmpty ? false : answers.removeFirst()
        }
    }

    private func roomRoute(_ room: String = "room_ABC") -> NotificationRoute {
        NotificationRoute(userInfo: ["room": room])!
    }

    /// The delivery's attempts run in their own tasks on the main actor; the test waits until the expected state
    /// shows, so the assertions do not depend on task scheduling. The wait is deadline-based: up to two seconds
    /// with a one-millisecond sleep between checks. When the condition never holds the test fails here naming
    /// the condition, instead of falling through silently and reading a half-run state.
    private func settle(_ until: String = "the expected state", _ body: @MainActor () -> Bool,
                        file: StaticString = #filePath, line: UInt = #line) async {
        let deadline = Date().addingTimeInterval(2)
        while Date() < deadline {
            if body() { return }
            try? await Task.sleep(nanoseconds: 1_000_000)
        }
        XCTFail("settle timed out after 2 s waiting until \(until)", file: file, line: line)
    }

    func testFrontedWindowOwnsEvaluatedView() async {
        let delivery = NotificationDelivery()
        let older = FakeShell("older")
        let newer = FakeShell("newer")
        older.key = true // the window the person is using is not the newest one
        delivery.targets.register(older)
        delivery.targets.register(newer)
        delivery.open(roomRoute(), ready: true)
        await settle("the fronted window's page takes the tap") { !older.scripts.isEmpty }
        XCTAssertEqual(older.activations, 1, "the window that is fronted is the one whose page navigates")
        guard !older.scripts.isEmpty else {
            // On a red tree the script may never arrive; index without unwrapping into a crash.
            return XCTFail("the fronted window's page was never navigated")
        }
        XCTAssertTrue(older.scripts[0].contains("room_ABC"))
        XCTAssertTrue(newer.scripts.isEmpty, "a background window's page is not navigated")
    }

    func testClosingNewestRestoresSurvivingView() async {
        let delivery = NotificationDelivery()
        let older = FakeShell("older")
        let newer = FakeShell("newer")
        delivery.targets.register(older)
        delivery.targets.register(newer)
        // The newest window closes; the surviving one takes the tap.
        delivery.targets.unregister(newer)
        delivery.open(roomRoute(), ready: true)
        await settle("the surviving view takes the tap") { !older.scripts.isEmpty }
        XCTAssertEqual(older.activations, 1)
        XCTAssertTrue(newer.scripts.isEmpty)
    }

    func testNoShellKeepsPendingRoute() async {
        // Regression guard, green on the test commit by design: an empty registry holds the tap on the parent
        // mirror too. It pins the cold-start shape, not a red/green pair.
        let delivery = NotificationDelivery()
        delivery.open(roomRoute(), ready: true) // a cold start: no shell exists yet
        XCTAssertEqual(delivery.pendingRoute, roomRoute(), "the tap waits for a shell")
        let shell = FakeShell("shell")
        delivery.targets.register(shell)
        shell.answers = [true]
        delivery.pageLoaded() // the shell's page finished loading
        await settle("the survivor takes the tap without a new load") { delivery.pendingRoute == nil }
        XCTAssertEqual(shell.scripts.count, 1)
    }

    func testReadyTargetSurvivesTheSharedSlotBeingEmpty() {
        // The seam the shell reads instead of its shared slot: after the newest window closed, the slot is empty
        // while the older view stays registered and ready. The parent mirror loses readiness with the slot, so
        // this fails on the test commit and passes on the fix.
        let delivery = NotificationDelivery()
        let older = FakeShell("older", ready: true)
        let newer = FakeShell("newer", ready: true)
        delivery.targets.register(older)
        delivery.targets.register(newer)
        delivery.targets.unregister(newer) // the newest window closed; the shared slot empties with it
        XCTAssertTrue(delivery.targets.hasReadyTarget, "the surviving view keeps the registry ready")
    }

    func testNoReadyTargetKeepsTheGateShut() {
        // The seam's other side: with nothing registered and ready, the shell must not hand the tap out.
        let delivery = NotificationDelivery()
        XCTAssertFalse(delivery.targets.hasReadyTarget)
        let shell = FakeShell("loading", ready: false)
        delivery.targets.register(shell)
        XCTAssertFalse(delivery.targets.hasReadyTarget, "a registered but not ready view does not open the gate")
    }
}
