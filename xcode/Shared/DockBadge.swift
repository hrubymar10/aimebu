/// The macOS Dock badge for the open Inbox items, independent of AppKit so the tests compile and run it.
enum DockBadge {
    /// The label for a count of open Inbox items: the number itself above 0, and `nil` (a clear badge) for 0, a signed-out `nil`, and a
    /// negative the page clamps away but the shell never trusts.
    static func label(for count: Int?) -> String? {
        guard let count, count > 0 else { return nil }
        return String(count)
    }
}
