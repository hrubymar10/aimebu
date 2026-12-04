import Foundation

/// What a button of an alert means. `NSApplication.ModalResponse` numbers the buttons from `alertFirstButtonReturn` = 1000 upwards in the
/// order they were added; these mappings take that number, so the choice logic is testable without AppKit.
enum UpdateChoice: Equatable {
    case openReleasePage
    case later
    case skipVersion

    /// Buttons, in the order the alert adds them: Open release page, Later, Skip this version. Anything else (a closed sheet) is Later.
    init(modalResponse raw: Int) {
        switch raw {
        case 1000: self = .openReleasePage
        case 1002: self = .skipVersion
        default: self = .later
        }
    }
}

extension SentryConsent {
    /// Buttons: Allow, Don't Allow. Only the first one allows; anything else (a closed sheet) is a denial.
    init(modalResponse raw: Int) { self = raw == 1000 ? .allowed : .denied }
}
