import Foundation

/// A request for a screen, from a `ccdad://open?mode=...` URL. `ccdad app`
/// opens one (internal/cli/app.go macOpenURL) because a URL reaches the app
/// whether it is starting or already running.
///
/// The parser is strict on purpose: any page or app on the machine can open
/// a ccdad:// URL, so exactly two spellings are accepted and everything else
/// -- another host, a path, a second query item, credentials, a port, a
/// fragment, a percent-encoded spelling of the same words -- is refused.
public enum OpenRequest: Equatable, Sendable {
    case full
    case mini

    public static let scheme = "ccdad"

    public static func parse(_ url: URL) -> OpenRequest? {
        guard let c = URLComponents(url: url, resolvingAgainstBaseURL: false),
              c.scheme == scheme, c.host == "open", c.path.isEmpty,
              c.user == nil, c.password == nil, c.port == nil, c.fragment == nil
        else { return nil }
        switch c.percentEncodedQuery {
        case "mode=full": return .full
        case "mode=mini": return .mini
        default: return nil
        }
    }
}

/// What the screen tells its shell through the document title.
public enum ScreenTitle {
    /// webui.ReopenTitle: the page's session ended or the daemon came back on
    /// a new port, and the shell must open a fresh URL from `ccdad app-url`.
    /// internal/webui pins the same string in TestReopenTitleSharedWithTheMacApp.
    public static let reopen = "ccdad: reopen"
}

/// How long to wait before the next attempt after failed ones: 2, 4, 8 ...
/// seconds, capped at a minute.
public enum Backoff {
    public static let cap: TimeInterval = 60

    public static func delay(afterFailures n: Int) -> TimeInterval {
        guard n > 0 else { return 0 }
        return min(cap, pow(2, Double(min(n, 16))))
    }
}

/// Decides when a title change means "reopen": on the change INTO the reopen
/// title, once, and not again until the title has been something else.
public struct ReopenTrigger: Sendable {
    private var armed = true

    public init() {}

    public mutating func observe(_ title: String?) -> Bool {
        guard title == ScreenTitle.reopen else {
            armed = true
            return false
        }
        defer { armed = false }
        return armed
    }
}
