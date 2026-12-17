import Foundation

/// The part of /v1/view the app reads. /v1/view wraps the document
/// `ccdad status --json` prints (internal/cli/status.go statusPayload); every
/// field here is optional unless that payload always writes it, because the
/// payload's contract is additive and absent keys mean "no reading", never
/// zero.
public struct ViewDocument: Decodable, Equatable, Sendable {
    public let status: Status
    public let notices: [String]

    public struct Status: Decodable, Equatable, Sendable {
        public let daemon: Daemon
        public let accounts: [Account]
        /// Claude Code's live account. Absent when no account is live, or
        /// when nobody could tell (liveUnreadable).
        public let activeUuid: String?
        /// Why the live account is unknown: Claude Code's login store could
        /// not be read (a locked keychain). Present only then, and it means
        /// activeUuid is absent for that reason, not because nobody is live.
        public let liveUnreadable: String?
        /// The account the Codex lane serves next, when there is one.
        public let codexServingUuid: String?
    }

    public struct Daemon: Decodable, Equatable, Sendable {
        /// "running", "stopped" or "unknown" (daemon.DaemonState).
        public let state: String
        public let error: String?
    }

    public struct Account: Decodable, Equatable, Sendable {
        public let uuid: String
        public let email: String
        public let alias: String?
        public let provider: String
        public let active: Bool
        public let disabled: Bool?
        public let usage: Usage?
        public let engine: Engine?

        /// What a person calls the account: its alias, else its email.
        public var name: String { (alias?.isEmpty == false ? alias : nil) ?? email }
    }

    public struct Usage: Decodable, Equatable, Sendable {
        public let headroomPct: Double?
        /// The binding window's threshold minus its utilization. At or below
        /// zero the window has reached the line the engine switches at.
        public let slack: Double?
        public let bindingWindow: String?
        public let windows: [String: Window]?
    }

    public struct Window: Decodable, Equatable, Sendable {
        public let utilizationPct: Double?
        public let resetsAt: Date?
    }

    public struct Engine: Decodable, Equatable, Sendable {
        /// daemon.AccountState. Never switched on exhaustively: a newer
        /// daemon may publish a state this app has never heard of.
        public let state: String?
    }

    /// Decodes a /v1/view answer.
    public static func decode(_ data: Data) throws -> ViewDocument {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { d in
            let s = try d.singleValueContainer().decode(String.self)
            guard let date = parseRFC3339(s) else {
                throw DecodingError.dataCorrupted(.init(codingPath: d.codingPath, debugDescription: "not an RFC 3339 time: \(s)"))
            }
            return date
        }
        return try decoder.decode(ViewDocument.self, from: data)
    }

    /// The account the icon and the widget judge (Build's liveAccount):
    /// Claude Code's live account, or, on a machine with no Claude account at
    /// all, the one the Codex lane serves. A machine with Claude accounts and
    /// none live is a logged-out Claude Code, which is worth a warn; a
    /// Codex-only machine never has a Claude live account.
    public var live: Account? {
        var id = status.activeUuid
        if id == nil, !status.accounts.contains(where: { $0.provider == "claude" }) {
            id = status.codexServingUuid
        }
        guard let id else { return nil }
        return status.accounts.first { $0.uuid == id }
    }
}

/// Go marshals time.Time as RFC 3339 with as many fractional digits as it
/// needs, including none, and ISO8601DateFormatter accepts either form but not
/// both, so both are tried.
func parseRFC3339(_ s: String) -> Date? {
    let fractional = ISO8601DateFormatter()
    fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    if let d = fractional.date(from: s) { return d }
    let whole = ISO8601DateFormatter()
    whole.formatOptions = [.withInternetDateTime]
    return whole.date(from: s)
}

extension ViewDocument.Account {
    /// The binding window's utilization: the window entry's own figure, else
    /// 100 minus the headroom the payload measured on that same window.
    public var bindingUtilization: Double? {
        guard let usage else { return nil }
        if let name = usage.bindingWindow, let pct = usage.windows?[name]?.utilizationPct {
            return pct
        }
        return usage.headroomPct.map { 100 - $0 }
    }

    /// When the binding window resets, if the reading said.
    public var bindingReset: Date? {
        guard let name = usage?.bindingWindow else { return nil }
        return usage?.windows?[name]?.resetsAt
    }
}
