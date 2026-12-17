import Foundation

/// How the widget spells a window name: the payload's key with its
/// underscores turned into spaces ("seven_day" reads "seven day"), and a plain
/// "no window reading" when the reading named none.
public enum WindowName {
    public static func display(_ name: String?) -> String {
        guard let name, !name.isEmpty else { return "no window reading" }
        return name.replacingOccurrences(of: "_", with: " ")
    }
}

/// A utilization percentage the way the dashboard prints one: whole points,
/// and "?" when there is no reading, never 0%.
public enum Percent {
    public static func display(_ pct: Double?) -> String {
        guard let pct else { return "?" }
        return "\(Int(pct.rounded()))%"
    }
}
