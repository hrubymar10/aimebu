import SwiftUI
#if os(macOS)
import AppKit
#endif

@main
struct aimebuApp: App {
    @StateObject private var model = AppModel()

    init() {
        NotificationCoordinator.shared.install()
        #if os(macOS)
        SentryReporter.shared.launch()
        UpdateChecker.shared.checkInBackground()
        #endif
    }

    var body: some Scene {
        WindowGroup {
            ContentView(model: model)
        }
        #if os(macOS)
        .commands {
            CommandGroup(after: .sidebar) {
                Button(AppCommands.reload.title) { model.reload() }
                    .keyboardShortcut(AppCommands.reload.key, modifiers: AppCommands.reload.modifiers)
            }
            CommandGroup(replacing: .appSettings) {
                Button("Settings…") { model.openSettings() }.keyboardShortcut(",", modifiers: .command)
                Button("Server…") { model.showSettings = true }.keyboardShortcut(",", modifiers: [.command, .shift])
            }
            // The standard About panel shows CFBundleShortVersionString (the numeric core); the full release name is AimebuVersion.
            CommandGroup(replacing: .appInfo) {
                Button("About aimebu") {
                    let version = UpdateChecker.currentVersion
                    NSApp.orderFrontStandardAboutPanel(options: [.applicationVersion: version.hasPrefix("v") ? String(version.dropFirst()) : version])
                }
                Button("Check for Updates…") { UpdateChecker.shared.checkNow() }
            }
            // Cmd+W closes the page's open dialog (or the server sheet) first, and the window only when nothing was open.
            CommandGroup(replacing: .saveItem) {
                Button("Close") {
                    Task {
                        if await !model.closeTopModal() { NSApp.keyWindow?.performClose(nil) }
                    }
                }
                .keyboardShortcut("w", modifiers: .command)
            }
        }
        #endif
    }
}
