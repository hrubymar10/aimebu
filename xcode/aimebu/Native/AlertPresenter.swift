#if os(macOS)
import AppKit

/// Shows an NSAlert as a sheet on the app's window and answers when a button is pressed. the modal-run call of NSAlert runs a nested event loop on
/// the main actor until the person answers, which froze the app when an alert came from an async task (the update check, the first-launch
/// crash-report prompt); a sheet leaves the main actor free, and the caller just awaits the answer.
@MainActor
enum AlertPresenter {
    /// The pressed button as `NSApplication.ModalResponse`. Before the app has a window (a prompt at launch) it waits for the first one.
    static func present(_ alert: NSAlert) async -> NSApplication.ModalResponse {
        let window = await anchorWindow()
        return await withCheckedContinuation { continuation in
            alert.beginSheetModal(for: window) { continuation.resume(returning: $0) }
        }
    }

    private static func currentWindow() -> NSWindow? {
        if let key = NSApp.keyWindow, !(key is NSPanel) { return key }
        return NSApp.windows.first { $0.isVisible && !($0 is NSPanel) && $0.canBecomeMain }
    }

    private final class Once { var done = false }

    private static func anchorWindow() async -> NSWindow {
        if let window = currentWindow() { return window }
        return await withCheckedContinuation { continuation in
            let once = Once()
            var token: NSObjectProtocol?
            token = NotificationCenter.default.addObserver(forName: NSWindow.didBecomeKeyNotification, object: nil, queue: .main) { note in
                guard !once.done, let window = note.object as? NSWindow, !(window is NSPanel) else { return }
                once.done = true
                if let token { NotificationCenter.default.removeObserver(token) }
                continuation.resume(returning: window)
            }
        }
    }
}
#endif
