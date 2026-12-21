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

    private(set) var pendingRoute: NotificationRoute?
    weak var evaluator: (any Evaluator)?
    /// True while an evaluation is out. The shell's current behavior runs one attempt freely and ignores its
    /// answer, so nothing sets this yet; the tests read it to wait out an attempt deterministically.
    private(set) var attemptInFlight = false
    var hasAttemptInFlight: Bool { attemptInFlight }

    /// A tap arrived. `ready` says the page is loaded and a view can take it; otherwise the tap waits for
    /// `pageLoaded`.
    func open(_ route: NotificationRoute, ready: Bool) {
        pendingRoute = route
        if ready { deliver() }
    }

    /// The page finished loading: a held tap can go out now.
    func pageLoaded() {
        deliver()
    }

    /// The page's web content process ended. The shell learns what to do about readiness; the tap itself goes
    /// where the shell's current behavior takes it.
    func processTerminated() -> RecoveryDecision {
        .none
    }

    /// The server changed or was forgotten: a tap meant for another server means nothing here. The shell's
    /// current behavior keeps the tap until the next load delivers it.
    func serverChanged() {}

    private func deliver() {
        guard let route = pendingRoute else { return }
        pendingRoute = nil
        Task { @MainActor [weak self] in
            guard let self else { return }
            _ = await self.evaluator?.evaluate(route.javaScript)
        }
    }
}
