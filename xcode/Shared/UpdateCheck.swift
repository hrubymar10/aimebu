import Foundation

/// A semantic version (semver.org 2.0.0): `2.0.0-alpha.22`, `v2.1.0`. A leading `v` and build metadata (`+...`) are accepted and
/// ignored; precedence follows the SemVer rules, so a pre-release sorts below its release and `alpha.2` below `alpha.10`.
struct SemVer: Equatable, Comparable {
    let major: Int
    let minor: Int
    let patch: Int
    let preRelease: [String]

    init?(_ text: String) {
        var rest = Substring(text.trimmingCharacters(in: .whitespacesAndNewlines))
        if rest.hasPrefix("v") { rest = rest.dropFirst() }
        if let plus = rest.firstIndex(of: "+") { rest = rest[rest.startIndex..<plus] }
        var pre: [String] = []
        if let dash = rest.firstIndex(of: "-") {
            let tail = rest[rest.index(after: dash)...]
            rest = rest[rest.startIndex..<dash]
            pre = tail.split(separator: ".", omittingEmptySubsequences: false).map(String.init)
            if pre.contains(where: { !SemVer.validIdentifier($0) }) { return nil }
        }
        let core = rest.split(separator: ".", omittingEmptySubsequences: false)
        guard core.count == 3, let major = SemVer.number(core[0]), let minor = SemVer.number(core[1]),
              let patch = SemVer.number(core[2]) else { return nil }
        self.major = major
        self.minor = minor
        self.patch = patch
        self.preRelease = pre
    }

    private static func number(_ part: Substring) -> Int? {
        guard !part.isEmpty, part.allSatisfy({ $0 >= "0" && $0 <= "9" }) else { return nil }
        if part.count > 1 && part.hasPrefix("0") { return nil }
        return Int(part)
    }

    /// A pre-release identifier is non-empty ASCII alphanumerics and hyphens; an all-digit one has no leading zero.
    private static func validIdentifier(_ id: String) -> Bool {
        guard !id.isEmpty, id.allSatisfy({ $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-") }) else { return false }
        if id.allSatisfy({ $0 >= "0" && $0 <= "9" }) && id.count > 1 && id.hasPrefix("0") { return false }
        return true
    }

    static func < (lhs: SemVer, rhs: SemVer) -> Bool {
        if lhs.major != rhs.major { return lhs.major < rhs.major }
        if lhs.minor != rhs.minor { return lhs.minor < rhs.minor }
        if lhs.patch != rhs.patch { return lhs.patch < rhs.patch }
        // A version without a pre-release is higher than the same version with one.
        if lhs.preRelease.isEmpty || rhs.preRelease.isEmpty { return !lhs.preRelease.isEmpty && rhs.preRelease.isEmpty }
        for (a, b) in zip(lhs.preRelease, rhs.preRelease) where a != b {
            let aNumber = Int(a), bNumber = Int(b)
            switch (aNumber, bNumber) {
            case let (x?, y?): return x < y
            case (.some, nil): return true // numeric identifiers sort below alphanumeric ones
            case (nil, .some): return false
            default: return a < b // ASCII order
            }
        }
        return lhs.preRelease.count < rhs.preRelease.count
    }
}

/// One GitHub release, as much of it as the check reads.
struct ReleaseInfo: Equatable {
    let tag: String
    let pageURL: URL
    let version: SemVer
}

/// Chooses the release aimebu-app-mac offers as an update. Pure: the caller fetches the JSON and holds the skip state.
enum UpdateCheck {
    /// The releases list of the aimebu repository, newest first, 30 at most.
    static let releasesURL = URL(string: "https://api.github.com/repos/hrubymar10/aimebu/releases?per_page=30")!

    private struct Entry: Decodable {
        let tag_name: String?
        let html_url: String?
        let draft: Bool?
    }

    /// The releases in the list that count: not a draft, a `v2.*` tag that parses as SemVer (pre-releases included), and a
    /// release page address that is an https URL. Throws when the data is not a JSON array of objects.
    static func releases(from data: Data) throws -> [ReleaseInfo] {
        let entries = try JSONDecoder().decode([Entry].self, from: data)
        return entries.compactMap { entry in
            guard entry.draft != true, let tag = entry.tag_name, tag.hasPrefix("v2."), let version = SemVer(tag),
                  version.major == 2, let page = entry.html_url, let url = URL(string: page), url.scheme == "https",
                  url.host != nil else { return nil }
            return ReleaseInfo(tag: tag, pageURL: url, version: version)
        }
    }

    /// The highest release by SemVer, or nil for an empty list. Equal precedence keeps the earlier entry.
    static func latest(_ releases: [ReleaseInfo]) -> ReleaseInfo? {
        var best: ReleaseInfo?
        for release in releases where best == nil || release.version > best!.version { best = release }
        return best
    }

    /// The release to offer: stable after that major has a stable release,
    /// otherwise including pre-releases, unless its tag was skipped (`honorSkip`).
    /// A skipped version hides only itself: the next higher release offers again. A `current` that is not a version (a
    /// development build says `dev`) never offers.
    static func offer(current: String, releases: [ReleaseInfo], skipped: Set<String>, honorSkip: Bool = true) -> ReleaseInfo? {
        guard let running = SemVer(current) else { return nil }
        let hasStable = releases.contains { $0.version.major == running.major && $0.version.preRelease.isEmpty }
        let candidates = releases.filter { $0.version.major == running.major && (!hasStable || $0.version.preRelease.isEmpty) }
        guard let best = latest(candidates), best.version > running else { return nil }
        if honorSkip && skipped.contains(best.tag) { return nil }
        return best
    }

    /// `releases(from:)` then `offer`; malformed JSON gives nil, as does an empty list.
    static func offer(current: String, json: Data, skipped: Set<String>, honorSkip: Bool = true) -> ReleaseInfo? {
        guard let list = try? releases(from: json) else { return nil }
        return offer(current: current, releases: list, skipped: skipped, honorSkip: honorSkip)
    }
}

/// The remembered choices of the update check: the versions the person skipped, and whether the check runs at all.
struct UpdateCheckSettings {
    static let enabledKey = "updateCheckEnabled"
    static let skippedKey = "updateSkippedVersions"

    let defaults: UserDefaults

    init(defaults: UserDefaults = .standard) { self.defaults = defaults }

    /// On unless the person turned it off.
    var enabled: Bool {
        get { defaults.object(forKey: Self.enabledKey) as? Bool ?? true }
        nonmutating set { defaults.set(newValue, forKey: Self.enabledKey) }
    }

    var skipped: Set<String> { Set(defaults.stringArray(forKey: Self.skippedKey) ?? []) }

    func skip(_ tag: String) {
        defaults.set(Array(skipped.union([tag])).sorted(), forKey: Self.skippedKey)
    }
}
