import Foundation
#if os(iOS)
import UIKit
#endif

/// Turns what a person types into the address of an aimebu server, and the address into the one the web view loads.
enum ServerURL {
    enum Failure: Error, Equatable, LocalizedError {
        case empty
        case unsupportedScheme(String)
        case noHost
        case malformed

        var errorDescription: String? {
            switch self {
            case .empty: return "Enter the address of your aimebu server."
            case .unsupportedScheme(let scheme): return "Only http:// and https:// addresses work, not \(scheme)://."
            case .noHost: return "The address has no host name."
            case .malformed: return "That is not a valid address."
            }
        }
    }

    /// `host:9996` and `https://host:9996/` give `https://host:9996/`. The scheme defaults to https, the host is lower-cased, a
    /// user name, password and fragment are dropped, and a `native` query item is stripped (the shell sets it itself on load).
    static func normalize(_ input: String) throws -> URL {
        let trimmed = input.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty { throw Failure.empty }
        var text = trimmed
        if let range = text.range(of: "://") {
            let scheme = String(text[text.startIndex..<range.lowerBound]).lowercased()
            if scheme != "http" && scheme != "https" { throw Failure.unsupportedScheme(scheme) }
        } else {
            text = "https://" + text
        }
        guard var components = URLComponents(string: text) else { throw Failure.malformed }
        guard let host = components.host, !host.isEmpty else { throw Failure.noHost }
        components.scheme = components.scheme?.lowercased()
        components.host = host.lowercased()
        components.user = nil
        components.password = nil
        components.fragment = nil
        if components.path.isEmpty { components.path = "/" }
        let kept = (components.queryItems ?? []).filter { $0.name != "native" }
        components.queryItems = kept.isEmpty ? nil : kept
        guard let url = components.url else { throw Failure.malformed }
        return url
    }

    /// The address the web view loads: the server address with `native=<platform>` (replacing any other `native` item).
    static func nativeURL(_ base: URL, platform: String) -> URL {
        guard var components = URLComponents(url: base, resolvingAgainstBaseURL: false) else { return base }
        var items = (components.queryItems ?? []).filter { $0.name != "native" }
        items.append(URLQueryItem(name: "native", value: platform))
        components.queryItems = items
        if components.path.isEmpty { components.path = "/" }
        return components.url ?? base
    }

    /// The unauthenticated v2 endpoint the preflight asks (`GET /api/setup/status`, internal/server/server.go:218).
    static func statusURL(_ base: URL) -> URL? {
        guard var components = URLComponents(url: base, resolvingAgainstBaseURL: false) else { return nil }
        let prefix = components.path.hasSuffix("/") ? String(components.path.dropLast()) : components.path
        components.path = prefix + "/api/setup/status"
        components.query = nil
        return components.url
    }

    /// The part a pin is kept under: the host, lower-cased.
    static func pinKey(_ url: URL) -> String? { url.host?.lowercased() }
}

/// The platform name the shell puts in `?native=`.
enum NativePlatform {
    static var current: String {
        #if os(macOS)
        return "macos"
        #elseif os(iOS)
        return UIDevice.current.userInterfaceIdiom == .pad ? "ipados" : "ios"
        #else
        return "ios"
        #endif
    }
}
