import Foundation

/// A notification tap's life inside the shell, independent of WebKit and SwiftUI so both targets compile and test
/// it. The tap waits while the page is not ready, is delivered through the page's own hooks once it is, and a
/// newer tap replaces an older one. The shell (`AppModel`) feeds the page's load events and provides the
/// evaluator that runs a route's script; the machine decides what happens to the tap at each of those moments.
@MainActor
final class NotificationDelivery {
    /// Runs a route's script in the page. The shell wraps `WKWebView.evaluateJavaScript`; the script answers with
    /// a Boolean saying whether the page took the tap.
    protocol Evaluator: AnyObject {
        func evaluate(_ script: String) async -> Bool
    }

    /// What the shell does after the page's web content process ended: reload on its own while recovery is left,
    /// or surface the failure for the person's Retry once it is not.
    enum RecoveryDecision: Equatable {
        case none
        case reload
        case surfaceFailure
    }

    /// The automatic reloads one incident of terminations may spend before the person must Retry.
    static let recoveryLimit = 2

    private(set) var pendingRoute: NotificationRoute?
    weak var evaluator: (any Evaluator)?
    /// One attempt in flight: while an evaluation runs, a newer tap waits for the slot instead of running beside
    /// it and reaching the page twice.
    private(set) var attemptInFlight = false
    /// Exposed for the tests, which wait out an attempt deterministically.
    var hasAttemptInFlight: Bool { attemptInFlight }
    /// Bumped whenever an attempt's outcome would no longer be meaningful, so a late completion changes nothing.
    private var attemptGeneration = 0
    /// Terminations of the web content process since the page last finished loading: one incident.
    private var terminationsWithoutLoad = 0

    /// A tap arrived. `ready` says the page is loaded and a view can take it; otherwise the tap waits for
    /// `pageLoaded`.
    func open(_ route: NotificationRoute, ready: Bool) {
        pendingRoute = route
        if ready { deliver() }
    }

    /// The page finished loading: a held tap can go out now, and a run of terminations is over.
    func pageLoaded() {
        terminationsWithoutLoad = 0
        deliver()
    }

    /// The page's web content process ended: the in-flight attempt is dead with its page, and a later completion
    /// of it must change nothing. The tap stays for the reloaded page; the shell reloads on its own while
    /// recovery is left and hands the failure to the person once it is not.
    func processTerminated() -> RecoveryDecision {
        attemptGeneration += 1
        attemptInFlight = false
        terminationsWithoutLoad += 1
        return terminationsWithoutLoad > Self.recoveryLimit ? .surfaceFailure : .reload
    }

    /// The server changed or was forgotten: a tap meant for another server means nothing here, so it is dropped
    /// instead of delivered on the next load.
    func serverChanged() {
        attemptGeneration += 1
        attemptInFlight = false
        pendingRoute = nil
    }

    private func deliver() {
        guard !attemptInFlight, let route = pendingRoute, let evaluator else { return }
        attemptInFlight = true
        attemptGeneration += 1
        let generation = attemptGeneration
        Task { @MainActor [weak self, evaluator] in
            let accepted = await evaluator.evaluate(route.javaScript)
            // A superseded attempt (the page ended, the server changed) leaves the slot and the tap as the
            // bumper left them.
            guard let self, self.attemptGeneration == generation else { return }
            self.attemptInFlight = false
            if accepted, route == self.pendingRoute {
                self.pendingRoute = nil
            } else if route != self.pendingRoute {
                self.deliver() // a newer tap waited for this slot: it gets its own attempt whether this one was taken or refused
            }
            // Refused and still the same tap: it stays for the page's next load; delivering again now would only spin.
        }
    }
}
