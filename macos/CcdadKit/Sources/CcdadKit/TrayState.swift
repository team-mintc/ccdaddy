import Foundation

/// The menu-bar icon's four states. The raw values are the basenames of the
/// template images under assets/desktop/tray.
///
/// The rule is internal/desktop/tray's Build, spelled again in Swift because
/// the macOS menu bar belongs to this app rather than to `ccdad tray`. Keep
/// the two in step: the same view must light the same icon on every desktop.
/// The one difference is where events come from. Build is fed /v1/events;
/// this app polls /v1/view, so a switch is the live account changing between
/// two polls, and the daemon's tick-failure warning (which the view does not
/// carry) is not seen.
public enum TrayState: String, Codable, CaseIterable, Sendable {
    case ok
    case switching
    case warn
    case error

    /// How long the icon says "switching" after the live account changed.
    /// Build holds a switch event for 10 seconds; a change seen by polling is
    /// already up to one poll late, so it is held for three polls.
    public static let switchingHold: TimeInterval = 30

    /// Live-account engine states that mean it should not or cannot carry the
    /// next prompt (Build's liveTrouble).
    static let troubleStates: Set<String> = ["exhausted", "empty", "quarantined", "needs-relogin"]

    /// The state a view means, in Build's precedence:
    ///
    ///  1. error: no view at all (the daemon could not be reached or proved
    ///     itself), or a daemon that is not running.
    ///  2. switching: the live account changed within switchingHold. It
    ///     outranks warn because a switch is the remedy a warn waits for.
    ///  3. warn: no accounts, no live account, a live account in a trouble
    ///     state, or a live account at or past its threshold (slack <= 0).
    ///  4. ok.
    public static func of(_ view: ViewDocument?, liveChangedAt: Date?, now: Date) -> TrayState {
        guard let view, view.status.daemon.state == "running" else {
            return .error
        }
        if let changed = liveChangedAt, now >= changed, now.timeIntervalSince(changed) < switchingHold {
            return .switching
        }
        guard !view.status.accounts.isEmpty, let live = view.live else {
            return .warn
        }
        if troubleStates.contains(live.engine?.state ?? "") {
            return .warn
        }
        if let slack = live.usage?.slack, slack <= 0 {
            return .warn
        }
        return .ok
    }
}

/// Remembers when the live account last changed between successive views.
/// The first live account seen is not a change: the app starting is not a
/// switch.
public struct LiveTracker: Sendable {
    private var last: String?
    public private(set) var changedAt: Date?

    public init() {}

    public mutating func observe(_ view: ViewDocument?, now: Date) {
        guard let id = view?.live?.uuid else { return }
        if let last, last != id {
            changedAt = now
        }
        last = id
    }
}
