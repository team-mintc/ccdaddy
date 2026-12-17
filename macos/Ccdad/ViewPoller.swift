import Foundation
import CcdadKit

/// Reads /v1/view on a timer, turns it into the icon's state, and hands the
/// widget its snapshot. One poller per app.
@MainActor
final class ViewPoller {
    /// The daemon rewrites its document only when something moved, and the
    /// usage it carries is polled on minutes; ten seconds keeps the icon
    /// current without making the daemon recompute its view needlessly.
    static let interval: TimeInterval = 10

    private let client: DaemonClient
    private let feed: WidgetFeed
    private let onState: (TrayState) -> Void
    private var tracker = LiveTracker()
    private var timer: Timer?
    private var inFlight = false

    init(client: DaemonClient, feed: WidgetFeed, onState: @escaping (TrayState) -> Void) {
        self.client = client
        self.feed = feed
        self.onState = onState
    }

    func start() {
        poll()
        let t = Timer(timeInterval: Self.interval, repeats: true) { [weak self] _ in
            MainActor.assumeIsolated { self?.poll() }
        }
        t.tolerance = 1
        RunLoop.main.add(t, forMode: .common)
        timer = t
    }

    private func poll() {
        guard !inFlight else { return }
        inFlight = true
        Task {
            defer { inFlight = false }
            var view: ViewDocument?
            var failure: String?
            do {
                view = try await client.view()
            } catch {
                failure = String(describing: error)
            }
            let now = Date()
            tracker.observe(view, now: now)
            let state = TrayState.of(view, liveChangedAt: tracker.changedAt, now: now)
            onState(state)
            feed.publish(WidgetSnapshot.from(view, state: state, failure: failure, now: now))
        }
    }
}
