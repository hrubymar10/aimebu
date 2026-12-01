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
    private var pendingNotification: NotificationRoute?

    init(pins: PinPolicy = PinPolicy(store: KeychainPinStore()), defaults: UserDefaults = .standard) {
        self.pins = pins
        self.defaults = defaults
        if let text = defaults.string(forKey: Self.serverKey), let url = try? ServerURL.normalize(text) { serverURL = url }
    }

    var host: String? { serverURL.flatMap(ServerURL.pinKey) }

    func connect(to url: URL) {
        serverURL = url
        defaults.set(url.absoluteString, forKey: Self.serverKey)
        trustIssue = nil
        reload()
    }

    func reload() {
        trustIssue = nil
        reloadToken += 1
    }

    func openNotification(_ route: NotificationRoute) {
        pendingNotification = route
        openPendingNotification()
    }

    func openPendingNotification() {
        guard loadState == .loaded, let webView, let route = pendingNotification else { return }
        pendingNotification = nil
        webView.evaluateJavaScript(route.javaScript)
    }

    /// Forgets the server and every cookie and cache the web view kept for it; the pin stays until it is reset.
    func forgetServer() async {
        serverURL = nil
        defaults.removeObject(forKey: Self.serverKey)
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
