import SwiftUI

/// A menu command the scenes share, kept apart from any view so a test can read its title, key and modifiers without a window.
struct AppCommand: Equatable {
    let title: String
    let key: KeyEquivalent
    let modifiers: EventModifiers
}

enum AppCommands {
    /// View → Reload (Cmd+R): the page loads again through `AppModel.reload`. A menu key equivalent is matched before the responder
    /// chain, so the web view does not keep the shortcut even while it has the keyboard.
    static let reload = AppCommand(title: "Reload", key: "r", modifiers: .command)
}
