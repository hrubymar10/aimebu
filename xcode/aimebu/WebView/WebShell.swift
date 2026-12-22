import SwiftUI
import WebKit
#if os(macOS)
import AppKit
#else
import UIKit
#endif

/// The page in a WKWebView. The server is loaded with `?native=<platform>`; the page's `notify` and `sound` messages come back here.
/// Cookies stay in the default (persistent) website data store; the app never sees or stores a password.
#if os(macOS)
struct WebShell: NSViewRepresentable {
    @ObservedObject var model: AppModel
    func makeCoordinator() -> WebShellCoordinator { WebShellCoordinator(model: model) }
    func makeNSView(context: Context) -> WKWebView { context.coordinator.makeWebView() }
    func updateNSView(_ webView: WKWebView, context: Context) { context.coordinator.update(webView) }
    static func dismantleNSView(_ webView: WKWebView, coordinator: WebShellCoordinator) { coordinator.tearDown(webView) }
}
#else
struct WebShell: UIViewRepresentable {
    @ObservedObject var model: AppModel
    func makeCoordinator() -> WebShellCoordinator { WebShellCoordinator(model: model) }
    func makeUIView(context: Context) -> WKWebView { context.coordinator.makeWebView() }
    func updateUIView(_ webView: WKWebView, context: Context) { context.coordinator.update(webView) }
    static func dismantleUIView(_ webView: WKWebView, coordinator: WebShellCoordinator) { coordinator.tearDown(webView) }
}
#endif

#if os(macOS)
/// The page is the whole window and scrolls inside its own panes, so the web view itself must not rubber-band: a trackpad scroll moved the whole
/// page and showed an empty strip around it. WebKit has no public switch for this on macOS, so every scroll view it puts inside is set to no
/// elasticity (the page's `overscroll-behavior: none` is the main fix; this is the belt to its braces).
final class ShellWebView: WKWebView {
    override func viewDidMoveToWindow() { super.viewDidMoveToWindow(); removeElasticity() }
    /// Walks the web view's subviews once; called when it joins a window and when a page has loaded (WebKit builds its inner views lazily), not on every layout pass.
    func removeElasticity() { Self.removeElasticity(in: self) }
    private static func removeElasticity(in view: NSView) {
        for subview in view.subviews {
            if let scroll = subview as? NSScrollView {
                scroll.verticalScrollElasticity = .none
                scroll.horizontalScrollElasticity = .none
            }
            removeElasticity(in: subview)
        }
    }
}
#else
typealias ShellWebView = WKWebView
#endif

@MainActor
final class WebShellCoordinator: NSObject, WKNavigationDelegate, WKUIDelegate, WKScriptMessageHandler, WKDownloadDelegate {
    private let model: AppModel
    private let sound = SoundPlayer()
    private var loadedURL: URL?
    private var loadedToken = -1
    private var downloadedFiles: [ObjectIdentifier: URL] = [:]
    /// This coordinator's own view, for the delivery target's window and page; the model's `webView` stays the
    /// slot the shell's menu items evaluate into.
    private weak var view: WKWebView?
    /// This view's page finished loading: a tap can reach it. Per view, because macOS shows one shell per window.
    private(set) var isReady = false

    init(model: AppModel) { self.model = model }

    func makeWebView() -> WKWebView {
        let controller = WKUserContentController()
        controller.add(self, name: "notify")
        controller.add(self, name: "sound")
        controller.add(self, name: "badge")
        let configuration = WKWebViewConfiguration()
        configuration.userContentController = controller
        configuration.websiteDataStore = .default()
        #if os(iOS)
        configuration.allowsInlineMediaPlayback = true
        #endif
        let webView = ShellWebView(frame: .zero, configuration: configuration)
        #if os(iOS)
        webView.scrollView.bounces = false // the outer view only: the panes inside the page scroll as they do in a browser
        #endif
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.isInspectable = true // every build, Release too; the targets' minimums (macOS 14, iOS 17) are above the API's
        view = webView
        model.webView = webView
        model.delivery.targets.register(self)
        load(in: webView)
        return webView
    }

    func tearDown(_ webView: WKWebView) {
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "notify")
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "sound")
        webView.configuration.userContentController.removeScriptMessageHandler(forName: "badge")
        isReady = false
        view = nil
        if model.webView === webView { model.webView = nil }
        model.delivery.targets.unregister(self)
    }

    func update(_ webView: WKWebView) {
        guard model.serverURL != loadedURL || model.reloadToken != loadedToken else { return }
        load(in: webView)
    }

    private func load(in webView: WKWebView) {
        guard let base = model.serverURL else { return }
        isReady = false
        loadedURL = base
        loadedToken = model.reloadToken
        Task { @MainActor in self.model.loadState = .loading } // not inside the view update that called this
        #if os(macOS)
        NSApp.dockTile.badgeLabel = nil // the page of the previous server may have left a count; the new page sets its own once it has one
        #endif
        webView.load(URLRequest(url: ServerURL.nativeURL(base, platform: NativePlatform.current)))
    }

    // MARK: Messages from the page

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage) {
        let body = message.body as? [String: Any] ?? [:]
        switch message.name {
        case "notify": NotificationCoordinator.shared.show(NotificationPayload(dictionary: body))
        case "sound": sound.play(soundID: body["sound_id"] as? String, volume: (body["volume"] as? NSNumber)?.doubleValue)
        case "badge": setBadge(count: body["count"])
        default: break
        }
    }

    /// The page's open-Inbox count on the Dock icon. WKScriptMessageHandler delivers on the main thread (the coordinator is @MainActor),
    /// where `NSApp.dockTile` lives; a null count (a signed-out page) and 0 clear it. Off macOS the page posts nothing to clear on sign-out
    /// anyway, and there is no Dock.
    private func setBadge(count: Any?) {
        #if os(macOS)
        NSApp.dockTile.badgeLabel = DockBadge.label(for: (count as? NSNumber)?.intValue)
        #endif
    }

    // MARK: Navigation

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        isReady = true
        model.loadState = .loaded
        #if os(macOS)
        (webView as? ShellWebView)?.removeElasticity()
        #endif
        model.openPendingNotification()
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) { failed(error) }

    /// The page's web content process can end while the app is suspended in the background (memory pressure ends
    /// it on iOS): the view goes blank but the shell still counts the page as loaded, so a notification tap's
    /// script would run into nothing and the tap would be lost. The current shell invalidates readiness, keeps
    /// the tap and reloads while recovery is left; a superseded shell's callback is ignored.
    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        isReady = false // this view's page is gone even when another shell stays current
        guard model.webView === webView else { return }
        model.webContentTerminated()
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) { failed(error) }

    private func failed(_ error: Error) {
        // A navigation the page replaced with another is cancelled, not failed; a refused certificate is cancelled too, and says why.
        if (error as? URLError)?.code == .cancelled && model.trustIssue == nil { return }
        model.loadState = .failed(model.trustIssue ?? error.localizedDescription)
    }

    /// A certificate the system trusts connects as usual; the pinned certificate is the only way past one it does not trust, and a pin stays
    /// authoritative for its host. Any other is refused here (`PinPolicy.answerOffMain`, the same decision as the preflight check's).
    func webView(_ webView: WKWebView, didReceive challenge: URLAuthenticationChallenge,
                 completionHandler: @escaping (URLSession.AuthChallengeDisposition, URLCredential?) -> Void) {
        // The pin lookup is a Keychain read, which waits for the person when macOS asks for access: never on the main thread. WebKit accepts
        // the completion handler later, so the answer is worked out on a background queue and delivered here afterwards.
        let pins = model.pins
        Task { @MainActor in
            let answer = await pins.answerOffMain(challenge)
            if let decision = answer.decision, decision != .trusted {
                self.model.trustIssue = PinPolicy.message(for: decision, host: answer.host)
            }
            completionHandler(answer.disposition, answer.credential)
        }
    }

    /// Links to another site, and links that ask for a new window, open in the system's browser.
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping (WKNavigationActionPolicy) -> Void) {
        let url = action.request.url
        let isHTTP = url?.scheme == "http" || url?.scheme == "https"
        switch DownloadPolicy.action(isHTTP: isHTTP, sameHost: url?.host?.lowercased() == model.host,
                                     newWindow: action.targetFrame == nil, requestedDownload: action.shouldPerformDownload) {
        case .allow: decisionHandler(.allow)
        case .download: decisionHandler(.download)
        case .external:
            if let url { openExternally(url) }
            decisionHandler(.cancel)
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse,
                 decisionHandler: @escaping (WKNavigationResponsePolicy) -> Void) {
        let decision = DownloadPolicy.response(canShowMIMEType: response.canShowMIMEType,
                                               isMainFrame: response.isForMainFrame)
        decisionHandler(decision == .download ? .download : .allow)
    }

    func webView(_ webView: WKWebView, navigationAction: WKNavigationAction, didBecome download: WKDownload) {
        download.delegate = self
    }

    func webView(_ webView: WKWebView, navigationResponse: WKNavigationResponse, didBecome download: WKDownload) {
        download.delegate = self
    }

    func download(_ download: WKDownload, decideDestinationUsing response: URLResponse,
                  suggestedFilename: String, completionHandler: @escaping (URL?) -> Void) {
        #if os(macOS)
        let answer = DownloadDestinationHandler(completionHandler)
        let panel = NSSavePanel()
        panel.nameFieldStringValue = suggestedFilename
        panel.begin { [panel, answer] result in answer.resolve(result == .OK ? panel.url : nil) }
        #else
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString, isDirectory: true)
        do {
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
            let name = (suggestedFilename as NSString).lastPathComponent
            let destination = directory.appendingPathComponent(name.isEmpty ? "download" : name)
            downloadedFiles[ObjectIdentifier(download)] = destination
            completionHandler(destination)
        } catch { completionHandler(nil) }
        #endif
    }

    func downloadDidFinish(_ download: WKDownload) {
        #if os(iOS)
        guard let url = downloadedFiles.removeValue(forKey: ObjectIdentifier(download)),
              let presenter = UIApplication.shared.connectedScenes.compactMap({ $0 as? UIWindowScene })
                .flatMap({ $0.windows }).first(where: { $0.isKeyWindow })?.rootViewController else { return }
        let sheet = UIActivityViewController(activityItems: [url], applicationActivities: nil)
        sheet.completionWithItemsHandler = { _, _, _, _ in try? FileManager.default.removeItem(at: url.deletingLastPathComponent()) }
        if let popover = sheet.popoverPresentationController {
            popover.sourceView = presenter.view
            popover.sourceRect = CGRect(x: presenter.view.bounds.midX, y: presenter.view.bounds.midY, width: 1, height: 1)
        }
        presenter.present(sheet, animated: true)
        #endif
    }

    func download(_ download: WKDownload, didFailWithError error: Error, resumeData: Data?) {
        #if os(iOS)
        if let url = downloadedFiles.removeValue(forKey: ObjectIdentifier(download)) {
            try? FileManager.default.removeItem(at: url.deletingLastPathComponent())
        }
        #endif
    }

    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        if action.shouldPerformDownload { return nil }
        if let url = action.request.url { openExternally(url) }
        return nil
    }

    private func openExternally(_ url: URL) {
        #if os(macOS)
        NSWorkspace.shared.open(url)
        #else
        UIApplication.shared.open(url)
        #endif
    }
}

/// The coordinator is the notification delivery's target for its own view: its readiness is per view, and its
/// window and page are resolved together at delivery time, so the window that is fronted is the one whose page
/// navigates.
extension WebShellCoordinator: NotificationTarget {
    var isKeyWindow: Bool { view?.window?.isKeyWindow ?? false }

    var isVisible: Bool {
        #if os(macOS)
        view?.window?.isVisible ?? false
        #else
        view?.window != nil
        #endif
    }

    func activateWindow() {
        #if os(macOS)
        view?.window?.makeKeyAndOrderFront(nil)
        #endif
    }

    func deliver(_ script: String) async -> Bool {
        guard let view, isReady else { return false }
        let result = try? await view.evaluateJavaScript(script)
        return (result as? Bool) ?? false
    }
}
