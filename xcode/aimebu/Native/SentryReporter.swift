#if os(macOS)
import AppKit
import Foundation
import Sentry

/// aimebu-app-mac's crash and error reporting. The SDK starts only when `SentryGate` allows it: a usable DSN in Info.plist
/// (`AimebuSentryDSN`), a non-Debug build, and the person's own Allow in this app's prompt. Errors and crashes only: no
/// tracing, no profiling, no PII, no debug output; `beforeSend` and `beforeBreadcrumb` scrub the aimebu-server address.
@MainActor
final class SentryReporter: ObservableObject {
    static let shared = SentryReporter()

    #if DEBUG
    static let isDebugBuild = true
    #else
    static let isDebugBuild = false
    #endif

    nonisolated private static let serverKey = "serverURL"

    private let rawDSN = Bundle.main.object(forInfoDictionaryKey: "AimebuSentryDSN") as? String
    private var started = false
    private var prompting = false

    @Published private(set) var consent: SentryConsent? = SentryConsent.load()

    /// False when this build reports nothing whatever the person chooses (no DSN, or a Debug build): settings hides the switch.
    var isAvailable: Bool { SentryGate.isAvailable(dsn: rawDSN, isDebugBuild: Self.isDebugBuild) }

    /// At launch: asks once when reporting is possible and unanswered, then starts the SDK if allowed.
    func launch() {
        guard SentryGate.shouldPrompt(dsn: rawDSN, isDebugBuild: Self.isDebugBuild, consent: consent) else {
            startIfAllowed()
            return
        }
        guard !prompting else { return }
        prompting = true
        // The prompt is a sheet that waits for the window; the SDK starts only after the answer, and never without Allow.
        Task {
            await prompt()
            prompting = false
            startIfAllowed()
        }
    }

    /// The settings switch.
    func setAllowed(_ allowed: Bool) {
        let choice: SentryConsent = allowed ? .allowed : .denied
        SentryConsent.save(choice)
        consent = choice
        if allowed {
            startIfAllowed()
        } else if started {
            SentrySDK.close()
            started = false
        }
    }

    private func prompt() async {
        let alert = NSAlert()
        alert.messageText = "Send crash reports?"
        alert.informativeText = "aimebu can send a report to its maintainers when this app crashes or hits an error. It contains the crash details and the app version, never your messages, and the address of your aimebu server is removed from it. You can change this later in Settings."
        alert.addButton(withTitle: "Allow")
        alert.addButton(withTitle: "Don't Allow")
        let choice = SentryConsent(modalResponse: await AlertPresenter.present(alert).rawValue)
        SentryConsent.save(choice)
        consent = choice
    }

    private func startIfAllowed() {
        guard !started, SentryGate.shouldStart(dsn: rawDSN, isDebugBuild: Self.isDebugBuild, consent: consent),
              let dsn = SentryGate.dsn(from: rawDSN) else { return }
        started = true
        SentrySDK.start { options in
            options.dsn = dsn
            // The setup wizard's snippet turns these on; this app keeps them off.
            options.sendDefaultPii = false
            options.debug = false
            // Errors and crashes only: tracesSampleRate stays nil (no tracing) and no profiling option is set.
            options.enableNetworkBreadcrumbs = false
            options.releaseName = "aimebu-app-mac@\(UpdateChecker.currentVersion)"
            options.beforeSend = { event in SentryReporter.scrub(event) }
            options.beforeBreadcrumb = { crumb in SentryReporter.scrub(crumb) }
        }
    }

    /// The server the person is connected to, read when an event is scrubbed (the SDK calls the hooks off the main actor).
    nonisolated private static func currentServer() -> URL? {
        UserDefaults.standard.string(forKey: serverKey).flatMap { try? ServerURL.normalize($0) }
    }

    nonisolated static func scrub(_ event: Event) -> Event {
        let server = currentServer()
        func clean(_ text: String) -> String { ServerAddressScrub.scrub(text, server: server) }
        if let old = event.message {
            // `formatted` is read-only in sentry-cocoa 9.x, so the message is rebuilt.
            let scrubbed = SentryMessage(formatted: clean(old.formatted))
            scrubbed.message = old.message.map(clean)
            scrubbed.params = old.params
            event.message = scrubbed
        }
        event.exceptions?.forEach { $0.value = $0.value.map(clean) }
        event.breadcrumbs = event.breadcrumbs?.map { scrub($0) }
        event.request?.url = event.request?.url.map(clean)
        event.request?.queryString = event.request?.queryString.map(clean)
        event.request?.headers = event.request?.headers?.mapValues(clean)
        event.transaction = event.transaction.map(clean)
        event.serverName = nil
        if let extra = event.extra { event.extra = ServerAddressScrub.scrub(any: extra, server: server) as? [String: Any] }
        if let tags = event.tags { event.tags = tags.mapValues(clean) }
        return event
    }

    nonisolated static func scrub(_ crumb: Breadcrumb) -> Breadcrumb {
        let server = currentServer()
        crumb.message = crumb.message.map { ServerAddressScrub.scrub($0, server: server) }
        // setData(value:key:) per key: the `data` setter is deprecated in 9.x and read-only in the next major version.
        for (key, value) in crumb.data ?? [:] { crumb.setData(value: ServerAddressScrub.scrub(any: value, server: server), key: key) }
        return crumb
    }
}
#endif
