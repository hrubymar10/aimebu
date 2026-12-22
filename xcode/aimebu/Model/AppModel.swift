import Foundation
import SwiftUI
import WebKit

enum LoadState: Equatable {
    case idle
    case loading
    case loaded
    case failed(String)
}

/// The state the shell's views share: the saved server, the load state, which sheet is open, and the pin policy.
@MainActor
final class AppModel: ObservableObject {
    private static let serverKey = "serverURL"

    @Published private(set) var serverURL: URL?
    @Published var loadState: LoadState = .idle
    @Published var showSettings = false
    /// Bumped to make the web view load again.
    @Published private(set) var reloadToken = 0
    /// A certificate refusal the web view met, kept for the overlay's message.
    @Published var trustIssue: String?

    let pins: PinPolicy
    private let defaults: UserDefaults
    weak var webView: WKWebView?
    /// The notification taps the shell holds and delivers; the machine is Shared so both targets test it.
    let delivery = NotificationDelivery()

    init(pins: PinPolicy = PinPolicy(store: KeychainPinStore()), defaults: UserDefaults = .standard) {
        self.pins = pins
        self.defaults = defaults
        if let text = defaults.string(forKey: Self.serverKey), let url = try? ServerURL.normalize(text) { serverURL = url }
        delivery.evaluator = self
    }

    var host: String? { serverURL.flatMap(ServerURL.pinKey) }

    func connect(to url: URL) {
        serverURL = url
        defaults.set(url.absoluteString, forKey: Self.serverKey)
        trustIssue = nil
        delivery.serverChanged()
        reload()
    }

    func reload() {
        trustIssue = nil
        reloadToken += 1
    }

    /// The page's web content process ended: reload on our own while the delivery's recovery is left, else
    /// surface the failure for the Retry overlay. A held tap stays for the recovered page.
    func webContentTerminated() {
        switch delivery.processTerminated() {
        case .none: break
        case .reload: reload()
        case .surfaceFailure: loadState = .failed("The page stopped running. Reopen it with Retry.")
        }
    }

    func openNotification(_ route: NotificationRoute) {
        delivery.open(route, ready: loadState == .loaded && webView != nil)
    }

    /// The page finished loading: the tap held for it can go out now.
    func openPendingNotification() {
        delivery.pageLoaded()
    }

    /// Forgets the server and every cookie and cache the web view kept for it; the pin stays until it is reset.
    func forgetServer() async {
        serverURL = nil
        defaults.removeObject(forKey: Self.serverKey)
        delivery.serverChanged()
        loadState = .idle
        let store = WKWebsiteDataStore.default()
        let records = await store.dataRecords(ofTypes: WKWebsiteDataStore.allWebsiteDataTypes())
        await store.removeData(ofTypes: WKWebsiteDataStore.allWebsiteDataTypes(), for: records)
    }

    /// Cmd+,: the page's own Settings once it has loaded; the shell's server settings while it has not.
    func openSettings() {
        if loadState == .loaded, let webView {
            webView.evaluateJavaScript("window.aimebuNativeOpenSettings && window.aimebuNativeOpenSettings()")
        } else {
            showSettings = true
        }
    }

    /// Cmd+W / Esc: closes the shell's sheet, else the page's open dialog; true when something was closed.
    func closeTopModal() async -> Bool {
        if showSettings { showSettings = false; return true }
        guard loadState == .loaded, let webView else { return false }
        let result = try? await webView.evaluateJavaScript("window.aimebuNativeCloseModal ? window.aimebuNativeCloseModal() : false")
        return (result as? Bool) ?? false
    }
}

extension AppModel: NotificationDelivery.Evaluator {
    /// Runs a route's script in the page; true when the page took the tap (its hook existed and was invoked).
    /// A missing hook, a page that is gone or a non-Boolean answer counts as not taken.
    func evaluate(_ script: String) async -> Bool {
        guard let webView else { return false }
        let result = try? await webView.evaluateJavaScript(script)
        return (result as? Bool) ?? false
    }
}
