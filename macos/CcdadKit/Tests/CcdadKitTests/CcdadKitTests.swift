import Foundation
import XCTest
@testable import CcdadKit

/// A /v1/view answer shaped like statusPayload's: one live account, one
/// candidate with an alias, one disabled account, one Codex account, and Go's
/// two time spellings (with and without fractional seconds).
let viewJSON = """
{
  "schemaVersion": 1,
  "status": {
    "schemaVersion": 1,
    "daemon": {"state": "running", "pid": 4242},
    "activeUuid": "u-live",
    "strategy": "hover",
    "accounts": [
      {"uuid": "u-live", "idx": 1, "ref": "1", "email": "live@example.com", "kind": "subscription",
       "provider": "claude", "active": true,
       "usage": {"fetchedAt": "2026-12-17T03:00:00.123456789Z", "headroomPct": 38, "slack": 12,
                 "windowThreshold": 50, "bindingWindow": "seven_day",
                 "windows": {"five_hour": {"utilizationPct": 20, "resetsAt": "2026-12-17T05:00:00Z"},
                             "seven_day": {"utilizationPct": 62, "resetsAt": "2026-12-20T00:00:00.5Z"}}},
       "engine": {"state": "active"}},
      {"uuid": "u-two", "idx": 2, "ref": "2", "email": "two@example.com", "alias": "work", "kind": "subscription",
       "provider": "claude", "active": false,
       "usage": {"fetchedAt": "2026-12-17T03:00:00Z", "headroomPct": 90, "slack": 40, "bindingWindow": "five_hour",
                 "windows": {"five_hour": {"utilizationPct": 10}}}},
      {"uuid": "u-off", "idx": 3, "ref": "3", "email": "off@example.com", "kind": "subscription",
       "provider": "claude", "active": false, "disabled": true},
      {"uuid": "u-codex", "idx": 1, "ref": "codex:1", "email": "c@example.com", "kind": "subscription",
       "provider": "codex", "active": false}
    ]
  },
  "notices": []
}
"""

func view(_ json: String = viewJSON) throws -> ViewDocument {
    try ViewDocument.decode(Data(json.utf8))
}

func replacing(_ pairs: [(String, String)]) throws -> ViewDocument {
    var s = viewJSON
    for (a, b) in pairs {
        precondition(s.contains(a), "fixture does not contain \(a)")
        s = s.replacingOccurrences(of: a, with: b)
    }
    return try view(s)
}

final class HealthProofTests: XCTestCase {
    /// The same vector TestProofVectorSharedWithTheMacApp pins on the Go side.
    func testProofMatchesTheGoVector() {
        XCTAssertEqual(
            HealthProof.proof(token: "0123456789abcdef", nonce: "00112233445566778899aabbccddeeff"),
            "044f1610a499af5a60960f8097b332bd7cbdf5008f58f895d6fd05fb5076106f")
    }

    func testNonceIsThirtyTwoHexDigitsAndFresh() {
        let a = HealthProof.nonce(), b = HealthProof.nonce()
        XCTAssertEqual(a.count, 32)
        XCTAssertTrue(a.allSatisfy { $0.isHexDigit })
        XCTAssertNotEqual(a, b)
    }

    func testMatchesComparesWholeStrings() {
        XCTAssertTrue(HealthProof.matches("abc", "abc"))
        XCTAssertFalse(HealthProof.matches("abc", "abd"))
        XCTAssertFalse(HealthProof.matches("abc", "abcd"))
        XCTAssertFalse(HealthProof.matches("", "a"))
    }
}

final class DiscoveryTests: XCTestCase {
    func testParsesTheDaemonsFile() throws {
        let d = try Discovery.parse(Data(#"{"schemaVersion":1,"port":51234,"token":"t","pid":9}"#.utf8))
        XCTAssertEqual(d, Discovery(port: 51234, token: "t", pid: 9))
        XCTAssertEqual(d.baseURL.absoluteString, "http://127.0.0.1:51234")
    }

    func testRefusesWhatReadDiscoveryRefuses() {
        let cases: [(String, Discovery.Failure)] = [
            (#"{"schemaVersion":2,"port":1,"token":"t","pid":1}"#, .schema(2)),
            (#"{"schemaVersion":1,"port":0,"token":"t","pid":1}"#, .unusable),
            (#"{"schemaVersion":1,"port":65536,"token":"t","pid":1}"#, .unusable),
            (#"{"schemaVersion":1,"port":1,"token":"","pid":1}"#, .unusable),
        ]
        for (json, want) in cases {
            XCTAssertThrowsError(try Discovery.parse(Data(json.utf8)), json) { err in
                XCTAssertEqual(err as? Discovery.Failure, want, json)
            }
        }
        XCTAssertThrowsError(try Discovery.parse(Data("not json".utf8)))
    }

    func testAMissingFileIsMissingNotUnreadable() {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        XCTAssertThrowsError(try Discovery.load(from: url)) { err in
            XCTAssertEqual(err as? Discovery.Failure, .missing)
        }
    }

    func testStoreFollowsCCDAD_HOME() {
        XCTAssertEqual(Discovery.storeDirectory(environment: ["CCDAD_HOME": "/tmp/store"]).path, "/tmp/store")
        XCTAssertTrue(Discovery.storeDirectory(environment: [:]).path.hasSuffix("/.ccdad"))
    }
}

final class ViewDocumentTests: XCTestCase {
    func testReadsTheLiveAccountsBindingWindow() throws {
        let v = try view()
        let live = try XCTUnwrap(v.live)
        XCTAssertEqual(live.name, "live@example.com")
        XCTAssertEqual(live.bindingUtilization, 62)
        XCTAssertEqual(live.bindingReset, ISO8601DateFormatter().date(from: "2026-12-20T00:00:00Z")!.addingTimeInterval(0.5))
    }

    func testAnAliasNamesTheAccount() throws {
        XCTAssertEqual(try view().status.accounts[1].name, "work")
    }

    /// A binding window whose entry carries no utilization falls back to the
    /// headroom measured on it.
    func testUtilizationFallsBackToHeadroom() throws {
        let v = try replacing([(#""seven_day": {"utilizationPct": 62, "#, #""seven_day": {"#)])
        XCTAssertEqual(v.live?.bindingUtilization, 62)
        let w = try replacing([(#""headroomPct": 38"#, #""headroomPct": 30"#),
                               (#""seven_day": {"utilizationPct": 62, "#, #""seven_day": {"#)])
        XCTAssertEqual(w.live?.bindingUtilization, 70)
    }

    func testNoActiveUuidIsNoLiveAccount() throws {
        XCTAssertNil(try replacing([(#""activeUuid": "u-live","#, "")]).live)
    }

    /// An unknown key or engine state is carried, not fatal: the payload's
    /// contract is additive.
    func testUnknownKeysAndStatesDecode() throws {
        let v = try replacing([(#""engine": {"state": "active"}"#, #""engine": {"state": "brand-new", "x": 1}, "future": true"#)])
        XCTAssertEqual(v.live?.engine?.state, "brand-new")
    }
}

final class TrayStateTests: XCTestCase {
    let now = Date(timeIntervalSince1970: 1_000_000)

    func state(_ v: ViewDocument?, changed: Date? = nil) -> TrayState {
        TrayState.of(v, liveChangedAt: changed, now: now)
    }

    func testEachArmOfTheRule() throws {
        let cases: [(String, ViewDocument?, Date?, TrayState)] = [
            ("healthy live account", try view(), nil, .ok),
            ("no view", nil, nil, .error),
            ("daemon stopped", try replacing([(#""state": "running""#, #""state": "stopped""#)]), nil, .error),
            ("daemon stopped outranks a switch", try replacing([(#""state": "running""#, #""state": "stopped""#)]), now, .error),
            ("no live account", try replacing([(#""activeUuid": "u-live","#, "")]), nil, .warn),
            ("live account exhausted", try replacing([(#""state": "active""#, #""state": "exhausted""#)]), nil, .warn),
            ("live account empty", try replacing([(#""state": "active""#, #""state": "empty""#)]), nil, .warn),
            ("live account quarantined", try replacing([(#""state": "active""#, #""state": "quarantined""#)]), nil, .warn),
            ("live account needs a login", try replacing([(#""state": "active""#, #""state": "needs-relogin""#)]), nil, .warn),
            ("at the threshold", try replacing([(#""slack": 12"#, #""slack": 0"#)]), nil, .warn),
            ("past the threshold", try replacing([(#""slack": 12"#, #""slack": -3.5"#)]), nil, .warn),
            ("no slack measured is not a warning", try replacing([(#""slack": 12,"#, "")]), nil, .ok),
            ("an unheard-of engine state", try replacing([(#""state": "active""#, #""state": "brand-new""#)]), nil, .ok),
            ("switched just now", try view(), now.addingTimeInterval(-5), .switching),
            ("switched long ago", try view(), now.addingTimeInterval(-TrayState.switchingHold), .ok),
            ("switch time in the future", try view(), now.addingTimeInterval(60), .ok),
        ]
        for (name, v, changed, want) in cases {
            XCTAssertEqual(state(v, changed: changed), want, name)
        }
    }

    func testNoAccountsIsAWarning() throws {
        let v = try view(#"{"schemaVersion":1,"status":{"daemon":{"state":"running"},"accounts":[]},"notices":[]}"#)
        XCTAssertEqual(state(v), .warn)
    }

    /// A switch outranks a warn: the switch is the remedy the warn waits for.
    func testSwitchingOutranksWarn() throws {
        let v = try replacing([(#""slack": 12"#, #""slack": -1"#)])
        XCTAssertEqual(state(v, changed: now), .switching)
    }

    /// On a machine with no Claude account the Codex lane's account is the
    /// one judged; with Claude accounts present, a missing live one is not
    /// papered over by Codex.
    func testCodexOnlyMachineJudgesTheServedAccount() throws {
        let codexOnly = try view(#"""
        {"schemaVersion":1,"notices":[],"status":{"daemon":{"state":"running"},"codexServingUuid":"c1",
         "accounts":[{"uuid":"c1","email":"c@example.com","provider":"codex","active":false,
                      "usage":{"slack":-2,"bindingWindow":"five_hour"}}]}}
        """#)
        XCTAssertEqual(codexOnly.live?.uuid, "c1")
        XCTAssertEqual(state(codexOnly), .warn)
        let loggedOut = try replacing([(#""activeUuid": "u-live","#, #""codexServingUuid": "u-codex","#)])
        XCTAssertNil(loggedOut.live)
    }

    func testRawValuesAreTheAssetBasenames() {
        XCTAssertEqual(TrayState.allCases.map(\.rawValue), ["ok", "switching", "warn", "error"])
    }

    func testTrackerCountsChangesNotTheFirstSighting() throws {
        var t = LiveTracker()
        t.observe(try view(), now: now)
        XCTAssertNil(t.changedAt, "the app starting is not a switch")
        t.observe(nil, now: now.addingTimeInterval(1))
        XCTAssertNil(t.changedAt, "a failed read is not a switch")
        t.observe(try view(), now: now.addingTimeInterval(2))
        XCTAssertNil(t.changedAt)
        let moved = try replacing([(#""activeUuid": "u-live""#, #""activeUuid": "u-two""#)])
        t.observe(moved, now: now.addingTimeInterval(3))
        XCTAssertEqual(t.changedAt, now.addingTimeInterval(3))
    }
}

final class WidgetSnapshotTests: XCTestCase {
    let t0 = Date(timeIntervalSince1970: 2_000_000_000)

    func testCarriesTheLiveLineAndTheOtherClaudeAccounts() throws {
        let s = WidgetSnapshot.from(try view(), state: .ok, failure: nil, now: t0)
        XCTAssertEqual(s.live?.name, "live@example.com")
        XCTAssertEqual(s.live?.window, "seven_day")
        XCTAssertEqual(s.live?.utilizationPct, 62)
        XCTAssertEqual(s.others.map(\.name), ["work"], "disabled and Codex accounts are left out")
        XCTAssertNil(s.problem)
    }

    func testNoViewCarriesTheFailure() {
        let s = WidgetSnapshot.from(nil, state: .error, failure: "api.json does not exist", now: t0)
        XCTAssertNil(s.live)
        XCTAssertEqual(s.problem, "api.json does not exist")
    }

    func testAStoppedDaemonIsAProblem() throws {
        let s = WidgetSnapshot.from(try replacing([(#""state": "running""#, #""state": "stopped""#)]), state: .error, failure: nil, now: t0)
        XCTAssertEqual(s.problem, "the ccdad daemon is stopped")
    }

    func testAnUnreadableLoginStoreIsNotNoLiveAccount() throws {
        let s = WidgetSnapshot.from(
            try replacing([(#""activeUuid": "u-live","#, #""liveUnreadable": "the keychain lookup timed out","#)]),
            state: .warn, failure: nil, now: t0)
        XCTAssertNil(s.live)
        XCTAssertEqual(s.problem, "the live account is unknown: its login store cannot be read")
    }

    func testWriteReportsOnlyContentChangesAndKeepsAHeartbeat() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let v = try view()
        XCTAssertTrue(try WidgetSnapshot.from(v, state: .ok, failure: nil, now: t0).write(into: dir))

        let soon = WidgetSnapshot.from(v, state: .ok, failure: nil, now: t0.addingTimeInterval(60))
        XCTAssertFalse(try soon.write(into: dir), "unchanged content must not reload the widget")
        XCTAssertEqual(WidgetSnapshot.read(from: dir)?.writtenAt, t0, "and inside a heartbeat it is not rewritten")

        let later = t0.addingTimeInterval(WidgetSnapshot.heartbeat)
        XCTAssertFalse(try WidgetSnapshot.from(v, state: .ok, failure: nil, now: later).write(into: dir),
                       "a heartbeat rewrite is still not a reload")
        XCTAssertEqual(WidgetSnapshot.read(from: dir)?.writtenAt, later, "but a heartbeat old file is rewritten")

        XCTAssertTrue(try WidgetSnapshot.from(v, state: .warn, failure: nil, now: later).write(into: dir))
        let back = try XCTUnwrap(WidgetSnapshot.read(from: dir))
        XCTAssertEqual(back.state, .warn)
        XCTAssertEqual(back.live?.id, "u-live")
    }

    func testStaleAfterThreeMissedHeartbeats() throws {
        let s = WidgetSnapshot.from(try view(), state: .ok, failure: nil, now: t0)
        XCTAssertFalse(s.isStale(at: t0.addingTimeInterval(WidgetSnapshot.staleAfter - 1)))
        XCTAssertTrue(s.isStale(at: t0.addingTimeInterval(WidgetSnapshot.staleAfter)))
    }
}

final class DisplayTests: XCTestCase {
    func testUnknownIsAQuestionMarkNeverZero() {
        XCTAssertEqual(Percent.display(nil), "?")
        XCTAssertEqual(Percent.display(0), "0%")
        XCTAssertEqual(Percent.display(61.6), "62%")
    }

    func testWindowNames() {
        XCTAssertEqual(WindowName.display("seven_day"), "seven day")
        XCTAssertEqual(WindowName.display(nil), "no window reading")
    }
}

final class ShellContractTests: XCTestCase {
    func testOpenRequestAcceptsExactlyTwoURLs() {
        XCTAssertEqual(OpenRequest.parse(URL(string: "ccdad://open?mode=full")!), .full)
        XCTAssertEqual(OpenRequest.parse(URL(string: "ccdad://open?mode=mini")!), .mini)
        for bad in [
            "ccdad://open", "ccdad://open?mode=", "ccdad://open?mode=MINI", "ccdad://open?mode=other",
            "ccdad://open?mode=mini&mode=full", "ccdad://open?mode=mini&x=1", "ccdad://open/x?mode=mini",
            "ccdad://open/?mode=mini", "ccdad://other?mode=mini", "ccdad://u:p@open?mode=mini",
            "ccdad://open:1?mode=mini", "ccdad://open?mode=mini#f", "http://open?mode=mini", "ccdad:open?mode=mini",
            "ccdad://open?mode=m%69ni", "ccdad://open?m%6Fde=full",
        ] {
            XCTAssertNil(OpenRequest.parse(URL(string: bad)!), bad)
        }
    }

    /// The same string as webui.ReopenTitle.
    func testReopenTitleIsTheGoConstant() {
        XCTAssertEqual(ScreenTitle.reopen, "ccdad: reopen")
    }

    func testReopenFiresOncePerTransition() {
        var t = ReopenTrigger()
        XCTAssertFalse(t.observe("ccdad"))
        XCTAssertTrue(t.observe("ccdad: reopen"))
        XCTAssertFalse(t.observe("ccdad: reopen"), "a repeated notification is not a new transition")
        XCTAssertFalse(t.observe(nil))
        XCTAssertFalse(t.observe("ccdad"))
        XCTAssertTrue(t.observe("ccdad: reopen"), "after another title, it fires again")
    }

    func testBackoffDoublesAndCaps() {
        XCTAssertEqual(Backoff.delay(afterFailures: 0), 0)
        XCTAssertEqual(Backoff.delay(afterFailures: 1), 2)
        XCTAssertEqual(Backoff.delay(afterFailures: 3), 8)
        XCTAssertEqual(Backoff.delay(afterFailures: 6), 60)
        XCTAssertEqual(Backoff.delay(afterFailures: 1000), 60)
    }
}
