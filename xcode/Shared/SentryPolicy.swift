import Foundation

/// The person's answer to aimebu-app-mac's own crash-report prompt (not the server's telemetry consent).
enum SentryConsent: String, Equatable {
    case allowed
    case denied

    static let key = "sentryConsent"

    /// nil until the person has answered.
    static func load(_ defaults: UserDefaults = .standard) -> SentryConsent? {
        defaults.string(forKey: key).flatMap(SentryConsent.init(rawValue:))
    }

    static func save(_ consent: SentryConsent, _ defaults: UserDefaults = .standard) {
        defaults.set(consent.rawValue, forKey: key)
    }
}

/// Decides whether the Sentry SDK may start. Pure, so a test can cover every case without ever calling the SDK.
enum SentryGate {
    /// The DSN a build carries (Info.plist `AimebuSentryDSN`): nil for a missing, empty or `off` value or one that is not an
    /// http(s) URL with a host, so a mistake in the build setting reports nothing instead of something unexpected.
    static func dsn(from raw: String?) -> String? {
        guard let text = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !text.isEmpty, text.lowercased() != "off",
              let url = URL(string: text), let scheme = url.scheme?.lowercased(), scheme == "https" || scheme == "http",
              let host = url.host, !host.isEmpty else { return nil }
        return text
    }

    /// The SDK starts only with a usable DSN, outside Debug builds, and after the person chose Allow.
    static func shouldStart(dsn raw: String?, isDebugBuild: Bool, consent: SentryConsent?) -> Bool {
        guard dsn(from: raw) != nil, !isDebugBuild else { return false }
        return consent == .allowed
    }

    /// Whether the prompt and the settings switch exist at all: a usable DSN in a non-Debug build.
    static func isAvailable(dsn raw: String?, isDebugBuild: Bool) -> Bool {
        dsn(from: raw) != nil && !isDebugBuild
    }

    /// The prompt shows when reporting is available and the person has not answered.
    static func shouldPrompt(dsn raw: String?, isDebugBuild: Bool, consent: SentryConsent?) -> Bool {
        isAvailable(dsn: raw, isDebugBuild: isDebugBuild) && consent == nil
    }
}

/// Removes the address of the aimebu-server the person connects to from anything an event carries.
enum ServerAddressScrub {
    static let placeholder = "[server]"

    /// The forms the address can take in a message, longest first: the URL as saved, without a trailing slash, `host:port`, `host`.
    static func needles(for server: URL?) -> [String] {
        guard let server, let host = server.host, !host.isEmpty else { return [] }
        var list = [server.absoluteString]
        if server.absoluteString.hasSuffix("/") { list.append(String(server.absoluteString.dropLast())) }
        if let port = server.port { list.append("\(host):\(port)") }
        list.append(host)
        return Array(Set(list.filter { !$0.isEmpty })).sorted { $0.count > $1.count }
    }

    static func scrub(_ text: String, server: URL?) -> String {
        var result = text
        for needle in needles(for: server) {
            result = result.replacingOccurrences(of: needle, with: placeholder, options: .caseInsensitive)
        }
        return result
    }

    /// Strings inside dictionaries and arrays are scrubbed too (breadcrumb data, event extras); keys and other values stay.
    static func scrub(any value: Any, server: URL?) -> Any {
        switch value {
        case let text as String: return scrub(text, server: server)
        case let dictionary as [String: Any]: return dictionary.mapValues { scrub(any: $0, server: server) }
        case let array as [Any]: return array.map { scrub(any: $0, server: server) }
        default: return value
        }
    }
}
