import Foundation

/// aimebu-app-mac checks only the two cask directories allowed by its sandbox entitlement.
enum HomebrewCask {
    static let roots = ["/opt/homebrew", "/usr/local"]

    static func installed(roots: [String] = HomebrewCask.roots, exists: (String) -> Bool = { FileManager.default.fileExists(atPath: $0) }) -> Bool {
        roots.contains { exists(($0 as NSString).appendingPathComponent("Caskroom/aimebu-app")) }
    }
}
