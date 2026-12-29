import Foundation

/// aimebu-app-mac checks only the two cask directories allowed by its sandbox entitlement.
enum HomebrewCask {
    static let roots = ["/opt/homebrew", "/usr/local"]

    /// The upgrade command the app shows and copies on a cask install: the tap-qualified cask name, because a plain
    /// `brew upgrade --cask aimebu-app` answers "already installed" when the cask comes from a tap (README.md,
    /// docs/apple.md, docs/release.md).
    static let upgradeCommand = "brew update && brew upgrade --cask hrubymar10/tap/aimebu-app"

    /// The app counts as cask-installed only when a `Caskroom/aimebu-app/<version>` directory for
    /// the version that is installed exists: a stale cask directory left by an older install must
    /// not redirect a separate (DMG) install's update offer to brew. The cask's directory is the
    /// tag without `v` (the tap strips it, scripts/app-tap.sh), while the app reports the tag as
    /// is (scripts/app-build.sh uses the tag for `AimebuVersion`), so the version is normalised
    /// here: one leading `v` is dropped. The caller passes the version from the bundle's
    /// Info.plist on disk, which can be newer than the running process after `brew upgrade`.
    /// Build metadata (`+...`, an untagged checkout's describe form) never matches a cask
    /// directory, and neither does an empty version or `dev`, the plain-Xcode-build version:
    /// those builds are not cask installs. The version directory sits inside the two
    /// entitlement paths, so the check reads nothing else.
    static func installed(roots: [String] = HomebrewCask.roots, version: String, exists: (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }) -> Bool {
        if version == "dev" || version.isEmpty { return false }
        if version.contains("+") { return false }
        var name = Substring(version)
        if name.hasPrefix("v") { name = name.dropFirst() }
        if name.isEmpty { return false }
        return roots.contains { exists(($0 as NSString).appendingPathComponent("Caskroom/aimebu-app/\(name)")) }
    }
}

/// What the update alert offers for the installed app.
enum UpdatePresentation: Equatable {
    /// The newest release is already installed on disk; the running copy must be restarted.
    case restart(version: String)
    /// A Homebrew cask install: offer the brew upgrade command to copy.
    case brewCommand(installed: String, tag: String)
    /// Any other install: offer the release page.
    case releasePage(installed: String, tag: String)
}

extension UpdateCheck {
    /// Reads `AimebuVersion` fresh from an Info.plist on disk. `Bundle.main`'s info dictionary is
    /// cached when the process starts, while `brew upgrade` replaces the bundle behind a running
    /// copy: only a fresh read sees the new version. Returns nil when the file is missing or
    /// unreadable, the key is absent, or the value is empty.
    static func infoPlistVersion(path: String, contents: (String) -> Data? = { FileManager.default.contents(atPath: $0) }) -> String? {
        guard let data = contents(path),
              let plist = try? PropertyListSerialization.propertyList(from: data, options: [], format: nil),
              let dictionary = plist as? [String: Any],
              let version = dictionary["AimebuVersion"] as? String,
              !version.isEmpty else { return nil }
        return version
    }

    /// Decides what the alert offers. The cask check uses the version installed on disk (falling
    /// back to the running version when the on-disk version is unknown), so a cask directory
    /// created by `brew upgrade` is found while the old process still runs. When that version is
    /// already the newest release, no download or brew command is needed: the app only has to be
    /// restarted. A stale cask directory for a different version still leaves a DMG install on
    /// the release page.
    static func presentation(running: String, onDisk: String?, release: ReleaseInfo, caskInstalled: (String) -> Bool) -> UpdatePresentation {
        let installed: String
        if let disk = onDisk, !disk.isEmpty {
            installed = disk
        } else {
            installed = running
        }
        if let runningVersion = SemVer(running), let installedVersion = SemVer(installed),
           installedVersion > runningVersion, installedVersion >= release.version {
            return .restart(version: installedVersion == release.version ? release.tag : installed)
        }
        if caskInstalled(installed) {
            return .brewCommand(installed: installed, tag: release.tag)
        }
        return .releasePage(installed: installed, tag: release.tag)
    }
}
