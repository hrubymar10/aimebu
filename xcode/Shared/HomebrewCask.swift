import Foundation

/// aimebu-app-mac checks only the two cask directories allowed by its sandbox entitlement.
enum HomebrewCask {
    static let roots = ["/opt/homebrew", "/usr/local"]

    /// The upgrade command the app shows and copies on a cask install: the tap-qualified cask name, because a plain
    /// `brew upgrade --cask aimebu-app` answers "already installed" when the cask comes from a tap (README.md,
    /// docs/apple.md, docs/release.md).
    static let upgradeCommand = "brew update && brew upgrade --cask hrubymar10/tap/aimebu-app"

    /// The app counts as cask-installed only when a `Caskroom/aimebu-app/<version>` directory for
    /// the version that is running exists: a stale cask directory left by an older install must
    /// not redirect a separate (DMG) install's update offer to brew. The cask's directory is the
    /// tag without `v` (the tap strips it, scripts/app-tap.sh), while the app reports the tag as
    /// is (scripts/app-build.sh uses the tag for `AimebuVersion`), so the version is normalised
    /// here: one leading `v` is dropped. Build metadata (`+...`, an untagged checkout's describe
    /// form) never matches a cask directory, and neither does an empty version or `dev`, the
    /// plain-Xcode-build version: those builds are not cask installs. The version directory sits
    /// inside the two entitlement paths, so the check reads nothing else.
    static func installed(roots: [String] = HomebrewCask.roots, version: String, exists: (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }) -> Bool {
        if version == "dev" || version.isEmpty { return false }
        if version.contains("+") { return false }
        var name = Substring(version)
        if name.hasPrefix("v") { name = name.dropFirst() }
        if name.isEmpty { return false }
        return roots.contains { exists(($0 as NSString).appendingPathComponent("Caskroom/aimebu-app/\(name)")) }
    }
}
