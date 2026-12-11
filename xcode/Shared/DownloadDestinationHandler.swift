import Foundation

/// WebKit must receive one destination even when the save panel is abandoned.
final class DownloadDestinationHandler {
    private var completion: ((URL?) -> Void)?

    init(_ completion: @escaping (URL?) -> Void) { self.completion = completion }

    func resolve(_ url: URL?) {
        let callback = completion
        completion = nil
        callback?(url)
    }

    deinit { completion?(nil) }
}
