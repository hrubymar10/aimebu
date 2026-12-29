#if os(macOS)
import AppKit
import Foundation

/// aimebu-app-mac's update check: asks GitHub for the releases list, and when a newer v2 release exists offers its page.
/// No download and no install: a cask install of the running version offers a command to copy; other installs offer the release page.
@MainActor
final class UpdateChecker {
    static let shared = UpdateChecker()

    private let settings = UpdateCheckSettings()
    private var running = false

    /// The version this build says it is (Info.plist `AimebuVersion`, written by `make app-build`); `dev` for a plain Xcode build.
    static var currentVersion: String {
        (Bundle.main.object(forInfoDictionaryKey: "AimebuVersion") as? String) ?? "dev"
    }

    /// The version in the app bundle's Info.plist on disk, read fresh: `brew upgrade` can replace
    /// the bundle while the old process still runs, and `Bundle.main` keeps its cached dictionary.
    static func installedVersionOnDisk(bundleURL: URL = Bundle.main.bundleURL) -> String? {
        UpdateCheck.infoPlistVersion(path: bundleURL.appendingPathComponent("Contents/Info.plist").path)
    }

    /// The check at launch: silent unless a newer, not skipped release exists, and off when the person turned it off.
    func checkInBackground() {
        guard settings.enabled else { return }
        Task { await check(manual: false) }
    }

    /// The menu item: ignores the toggle and the skip list, and says so when there is nothing newer or the check failed.
    func checkNow() { Task { await check(manual: true) } }

    private func check(manual: Bool) async {
        guard !running else { return }
        running = true
        defer { running = false }
        let current = Self.currentVersion
        var request = URLRequest(url: UpdateCheck.releasesURL, timeoutInterval: 15)
        request.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
        request.setValue("aimebu-app-mac", forHTTPHeaderField: "User-Agent")
        let data: Data
        do {
            let (body, response) = try await URLSession.shared.data(for: request)
            guard (response as? HTTPURLResponse)?.statusCode == 200 else { throw URLError(.badServerResponse) }
            data = body
        } catch {
            if manual { await info("Could not check for updates", error.localizedDescription) }
            return
        }
        if let release = UpdateCheck.offer(current: current, json: data, skipped: settings.skipped, honorSkip: !manual) {
            await present(release, current: current)
        } else if manual {
            await info("aimebu is up to date", SemVer(current) == nil ? "This is a development build (\(current))." : "You have \(current), the newest release.")
        }
    }

    private func present(_ release: ReleaseInfo, current: String) async {
        let presentation = UpdateCheck.presentation(
            running: current,
            onDisk: Self.installedVersionOnDisk(),
            release: release,
            caskInstalled: { HomebrewCask.installed(version: $0) }
        )
        let alert = NSAlert()
        switch presentation {
        case .restart(let version):
            alert.messageText = "aimebu \(version) is already installed"
            alert.informativeText = "Restart aimebu to use it."
            alert.addButton(withTitle: "OK")
            _ = await AlertPresenter.present(alert)
            return
        case .brewCommand(let installed, _):
            alert.messageText = "aimebu \(release.tag) is available"
            alert.informativeText = "You have \(installed). Installed with Homebrew. Run \(HomebrewCask.upgradeCommand) to update."
            alert.addButton(withTitle: "Copy command")
        case .releasePage(let installed, _):
            alert.messageText = "aimebu \(release.tag) is available"
            alert.informativeText = "You have \(installed). The release page has the download; this app does not install updates itself."
            alert.addButton(withTitle: "Open release page")
        }
        alert.addButton(withTitle: "Later")
        alert.addButton(withTitle: "Skip this version")
        switch UpdateChoice(modalResponse: await AlertPresenter.present(alert).rawValue) {
        case .openReleasePage:
            if case .brewCommand(_, _) = presentation {
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(HomebrewCask.upgradeCommand, forType: .string)
            } else {
                NSWorkspace.shared.open(release.pageURL)
            }
        case .skipVersion: settings.skip(release.tag)
        case .later: break
        }
    }

    private func info(_ title: String, _ detail: String) async {
        let alert = NSAlert()
        alert.messageText = title
        alert.informativeText = detail
        alert.addButton(withTitle: "OK")
        _ = await AlertPresenter.present(alert)
    }
}
#endif
