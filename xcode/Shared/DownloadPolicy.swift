import Foundation

enum DownloadPolicy {
    enum Decision: Equatable { case allow, download, external }

    static func action(isHTTP: Bool, sameHost: Bool, newWindow: Bool, requestedDownload: Bool) -> Decision {
        if requestedDownload { return sameHost || !isHTTP ? .download : .external }
        if isHTTP && (!sameHost || newWindow) { return .external }
        return .allow
    }

    static func response(canShowMIMEType: Bool, isMainFrame: Bool) -> Decision {
        !canShowMIMEType && isMainFrame ? .download : .allow
    }
}
