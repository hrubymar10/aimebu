import XCTest

/// The tap delivery's decisions, driven through a recorded shell view: a tap waits for a loaded page, the page's
/// answer decides whether the tap was taken, one attempt runs at a time, a late completion cannot clear a newer
/// tap, and the shell reloads through a bounded number of terminations before the person must Retry.
@MainActor
final class NotificationDeliveryTests: XCTestCase {
    /// A shell view as the delivery sees it: records every script, answers from a queue, and holds an evaluation
    /// in flight until the test releases it, so a completion can land after the state around it moved on.
    private final class FakeShell: NotificationTarget {
        private(set) var scripts: [String] = []
        var answers: [Bool] = []
        var ready = true
        var gate = false
        private var waiters: [CheckedContinuation<Void, Never>] = []

        var isReady: Bool { ready }
        var isKeyWindow: Bool { false }
        var isVisible: Bool { true }
        func activateWindow() {}
        func deliver(_ script: String) async -> Bool {
            scripts.append(script)
            if gate { await withCheckedContinuation { waiters.append($0) } }
            return answers.isEmpty ? false : answers.removeFirst()
        }
        func release() {
            let waiters = waiters
            self.waiters = []
            waiters.forEach { $0.resume() }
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

    func testTerminationQueuesTapUntilRecovery() async {
        let shell = FakeShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        // A tap arrives while the page is down: it waits.
        delivery.open(roomRoute(), ready: false)
        XCTAssertEqual(delivery.pendingRoute, roomRoute())
        XCTAssertEqual(shell.scripts.count, 0, "a tap waits for a loaded page")
        // The page's process ends while the tap waits: the shell reloads on its own, and the tap stays.
        XCTAssertEqual(delivery.processTerminated(), .reload)
        XCTAssertEqual(delivery.pendingRoute, roomRoute(), "a termination keeps the tap for the reloaded page")
        // The reloaded page comes up: the tap goes out once.
        shell.answers = [true]
        delivery.pageLoaded()
        await settle("the reloaded page takes the tap") { delivery.pendingRoute == nil }
        XCTAssertEqual(shell.scripts.count, 1)
    }

    func testRepeatedTerminationShowsRetry() {
        let delivery = NotificationDelivery()
        // Terminations of one incident reload on their own only while recovery is left...
        XCTAssertEqual(delivery.processTerminated(), .reload)
        XCTAssertEqual(delivery.processTerminated(), .reload)
        // ... then the shell hands the failure to the person instead of reloading forever.
        XCTAssertEqual(delivery.processTerminated(), .surfaceFailure)
        // A page that finishes loading ends the incident: recovery is available again.
        delivery.pageLoaded()
        XCTAssertEqual(delivery.processTerminated(), .reload)
    }

    func testFailedEvaluationRetainsRoute() async {
        let shell = FakeShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        shell.gate = true
        shell.answers = [false, true] // the first attempt is refused, the retry is taken
        delivery.open(roomRoute(), ready: true)
        await settle("the first attempt is parked at the gate") { shell.scripts.count == 1 } // parked at the gate
        shell.gate = false
        shell.release() // the page refuses the tap
        await settle("the refused attempt is wound down") { !delivery.hasAttemptInFlight }
        XCTAssertEqual(delivery.pendingRoute, roomRoute(), "a tap the page could not take stays for the next load")
        delivery.pageLoaded() // the page loads again: the retained tap goes out once
        await settle("the retry delivers the retained tap") { delivery.pendingRoute == nil }
        XCTAssertEqual(shell.scripts.count, 2, "the retained tap is delivered again once, not twice")
    }

    func testRefusedAttemptLetsANewerTapDeliver() async {
        let shell = FakeShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        shell.gate = true
        shell.answers = [false, false] // both attempts are refused
        // The first tap's attempt is in flight, parked at the gate.
        delivery.open(roomRoute("room_ONE"), ready: true)
        await settle("the first attempt is parked at the gate") { shell.scripts.count == 1 }
        // A newer tap arrives while the first attempt is still out.
        delivery.open(roomRoute("room_TWO"), ready: true)
        shell.gate = false
        shell.release() // the first attempt is refused: the newer tap gets its own attempt, not a silent drop
        await settle("the newer tap gets its own attempt") { shell.scripts.count == 2 }
        XCTAssertEqual(delivery.pendingRoute?.roomID, "room_TWO", "a refused tap stays for the next load")
        await settle("the refused attempt is wound down") { !delivery.hasAttemptInFlight }
        XCTAssertEqual(shell.scripts.count, 2, "a refusal does not retry itself")
    }

    func testMissingHookDoesNotConsumeTap() {
        // The wrapper answers with a Boolean, so the shell learns the page had no hook to take the tap instead of
        // a successful-looking evaluation into nothing.
        let route = NotificationRoute(userInfo: ["room": "room_ABC", "msg_id": "msg_DEF"])
        XCTAssertEqual(
            route?.javaScript,
            "typeof window.aimebuNativeOpenRoom === 'function' ? (window.aimebuNativeOpenRoom.apply(null, [\"room_ABC\",\"msg_DEF\"]), true) : false"
        )
        let inbox = NotificationRoute(userInfo: ["inbox": "inb_DEF"])
        XCTAssertEqual(
            inbox?.javaScript,
            "typeof window.aimebuNativeOpenInboxItem === 'function' ? (window.aimebuNativeOpenInboxItem.apply(null, [\"inb_DEF\"]), true) : false"
        )
    }

    /// Regression guard, green on both trees: on the parent each open() clears the pending tap eagerly and
    /// both attempts still run, so the final script count and pending state coincide with the fix's. It pins
    /// the slot discipline the fix keeps explicit.
    func testStaleCompletionCannotClearNewTap() async {
        let shell = FakeShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        shell.gate = true
        shell.answers = [true, true]
        // The first tap's attempt is in flight, held at the gate.
        delivery.open(roomRoute("room_ONE"), ready: true)
        await settle("the first attempt is held at the gate") { shell.scripts.count == 1 }
        // A newer tap arrives while the first attempt is still out: it waits for the slot instead of running
        // beside it.
        delivery.open(roomRoute("room_TWO"), ready: true)
        XCTAssertEqual(shell.scripts.count, 1, "one attempt in flight")
        // The first attempt's answer lands: it delivered its own route, so the newer tap is still pending and
        // goes out once the slot is free.
        shell.gate = false
        shell.release()
        await settle("the newer tap goes out once the slot is free") { shell.scripts.count == 2 }
        XCTAssertEqual(shell.scripts.count, 2)
        await settle("the newer tap is cleared by its own answer") { delivery.pendingRoute == nil }
        XCTAssertNil(delivery.pendingRoute, "the newer tap is cleared by its own answer, not the stale one")
    }

    func testServerChangeDropsPendingTap() async {
        let shell = FakeShell()
        let delivery = NotificationDelivery()
        delivery.targets.register(shell)
        delivery.open(roomRoute(), ready: false)
        // Another server, or a forgotten one, makes the held tap meaningless: it is dropped, not delivered there.
        delivery.serverChanged()
        XCTAssertNil(delivery.pendingRoute)
        delivery.pageLoaded()
        XCTAssertEqual(shell.scripts.count, 0, "the dropped tap is not delivered")
    }
}
