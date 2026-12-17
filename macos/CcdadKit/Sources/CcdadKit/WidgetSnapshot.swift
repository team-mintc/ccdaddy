import Foundation

/// What the app hands the widget through the App Group container. WidgetKit
/// cannot reach the daemon itself (it is sandboxed and cannot run ccdad), so
/// the app writes this on every view that changes it, and the widget only
/// ever reads it.
public struct WidgetSnapshot: Codable, Equatable, Sendable {
    public static let fileName = "widget-snapshot.json"
    /// How many other accounts the medium widget lists.
    public static let othersLimit = 3
    /// How often an app whose view has not changed still rewrites the file,
    /// so writtenAt keeps saying the app is alive.
    public static let heartbeat: TimeInterval = 10 * 60
    /// How old a snapshot may be before the widget stops presenting it as
    /// current: three heartbeats missed means the app is not running.
    public static let staleAfter: TimeInterval = 30 * 60

    public struct Line: Codable, Equatable, Sendable {
        /// The account's uuid: two accounts can share an email.
        public let id: String
        public let name: String
        public let window: String?
        public let utilizationPct: Double?
        public let resetsAt: Date?

        public init(id: String, name: String, window: String?, utilizationPct: Double?, resetsAt: Date?) {
            self.id = id
            self.name = name
            self.window = window
            self.utilizationPct = utilizationPct
            self.resetsAt = resetsAt.map(wholeSeconds)
        }
    }

    public let state: TrayState
    /// The live account, or nil when there is none or no view.
    public let live: Line?
    /// Other enabled Claude accounts, least used first.
    public let others: [Line]
    /// Why there is no live line, for a person to read.
    public let problem: String?
    /// When the app wrote this. It is not part of what the widget shows, so
    /// it is left out of sameContent.
    public let writtenAt: Date

    public init(state: TrayState, live: Line?, others: [Line], problem: String?, writtenAt: Date) {
        self.state = state
        self.live = live
        self.others = others
        self.problem = problem
        self.writtenAt = wholeSeconds(writtenAt)
    }

    /// Whether two snapshots show the same thing.
    public func sameContent(as other: WidgetSnapshot) -> Bool {
        state == other.state && live == other.live && others == other.others && problem == other.problem
    }

    /// Whether the snapshot is too old to present as current at date.
    public func isStale(at date: Date) -> Bool {
        date.timeIntervalSince(writtenAt) >= Self.staleAfter
    }

    /// The snapshot a view (or the failure to get one) means.
    public static func from(_ view: ViewDocument?, state: TrayState, failure: String?, now: Date) -> WidgetSnapshot {
        guard let view else {
            return WidgetSnapshot(state: state, live: nil, others: [], problem: failure ?? "ccdad is not reachable", writtenAt: now)
        }
        let line: (ViewDocument.Account) -> Line = {
            Line(id: $0.uuid, name: $0.name, window: $0.usage?.bindingWindow, utilizationPct: $0.bindingUtilization, resetsAt: $0.bindingReset)
        }
        let live = view.live
        let others = view.status.accounts
            .filter { $0.provider == "claude" && $0.uuid != live?.uuid && $0.disabled != true }
            .sorted { ($0.bindingUtilization ?? .infinity) < ($1.bindingUtilization ?? .infinity) }
            .prefix(othersLimit)
            .map(line)
        var problem: String?
        if view.status.daemon.state != "running" {
            problem = "the ccdad daemon is \(view.status.daemon.state)"
        } else if live == nil && view.status.liveUnreadable != nil {
            // Not "no account is live": nobody could read which one is.
            problem = "the live account is unknown: its login store cannot be read"
        } else if live == nil {
            problem = "no account is live"
        }
        return WidgetSnapshot(state: state, live: live.map(line), others: others, problem: problem, writtenAt: now)
    }

    public func encoded() throws -> Data {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys]
        encoder.dateEncodingStrategy = .iso8601
        return try encoder.encode(self)
    }

    public static func decode(_ data: Data) throws -> WidgetSnapshot {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .iso8601
        return try decoder.decode(WidgetSnapshot.self, from: data)
    }

    /// Writes the snapshot into dir when what it shows changed, or when the
    /// file is older than a heartbeat. Returns whether what it shows changed,
    /// which is when the widget's timeline needs reloading; a heartbeat alone
    /// does not spend WidgetKit's reload budget.
    @discardableResult
    public func write(into dir: URL) throws -> Bool {
        let existing = Self.read(from: dir)
        let changed = existing.map { !sameContent(as: $0) } ?? true
        if !changed, let existing, writtenAt.timeIntervalSince(existing.writtenAt) < Self.heartbeat {
            return false
        }
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        try encoded().write(to: dir.appendingPathComponent(Self.fileName), options: .atomic)
        return changed
    }

    public static func read(from dir: URL) -> WidgetSnapshot? {
        guard let data = try? Data(contentsOf: dir.appendingPathComponent(fileName)) else { return nil }
        return try? decode(data)
    }
}

/// The file stores times to the second, so they are cut to the second before
/// they are compared: a reset at 12:00:00.5 read back as 12:00:00 would
/// otherwise read as a change on every poll.
func wholeSeconds(_ d: Date) -> Date {
    Date(timeIntervalSince1970: d.timeIntervalSince1970.rounded(.down))
}
