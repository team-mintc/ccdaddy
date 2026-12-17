import CcdadKit
import SwiftUI
import WidgetKit

/// The widget: the live account, its binding window's utilization, and when
/// that window resets. WidgetKit cannot host a web view, so this is the one
/// ccdad screen drawn natively; it reads only what the app wrote into the App
/// Group container.
@main
struct CcdadWidgetBundle: WidgetBundle {
    var body: some Widget {
        CcdadWidget()
    }
}

struct CcdadWidget: Widget {
    var body: some WidgetConfiguration {
        StaticConfiguration(kind: "CcdadWidget", provider: SnapshotProvider()) { entry in
            CcdadWidgetView(entry: entry)
                .containerBackground(.fill.tertiary, for: .widget)
        }
        .configurationDisplayName("ccdad")
        .description("The live account, its binding window, and when it resets.")
        .supportedFamilies([.systemSmall, .systemMedium])
    }
}

struct SnapshotEntry: TimelineEntry {
    let date: Date
    let snapshot: WidgetSnapshot?
}

struct SnapshotProvider: TimelineProvider {
    /// The app reloads the timeline whenever the snapshot changes; this is
    /// only the fallback re-read for an app that has stopped writing.
    static let refresh: TimeInterval = 15 * 60

    func placeholder(in context: Context) -> SnapshotEntry {
        SnapshotEntry(date: Date(), snapshot: nil)
    }

    func getSnapshot(in context: Context, completion: @escaping (SnapshotEntry) -> Void) {
        completion(SnapshotEntry(date: Date(), snapshot: AppGroup.container().flatMap(WidgetSnapshot.read)))
    }

    func getTimeline(in context: Context, completion: @escaping (Timeline<SnapshotEntry>) -> Void) {
        let now = Date()
        let snapshot = AppGroup.container().flatMap(WidgetSnapshot.read)
        var entries = [SnapshotEntry(date: now, snapshot: snapshot)]
        // If the app stops writing, the same snapshot turns stale on its own
        // at the moment it becomes too old, without waiting for a reload.
        if let snapshot, !snapshot.isStale(at: now) {
            entries.append(SnapshotEntry(date: snapshot.writtenAt.addingTimeInterval(WidgetSnapshot.staleAfter), snapshot: snapshot))
        }
        var next = now.addingTimeInterval(Self.refresh)
        // A reset inside the window changes what the widget should say even
        // if nothing else does.
        if let reset = snapshot?.live?.resetsAt, reset > now, reset < next {
            next = reset
        }
        completion(Timeline(entries: entries, policy: .after(next)))
    }
}

struct CcdadWidgetView: View {
    let entry: SnapshotEntry
    @Environment(\.widgetFamily) private var family

    var body: some View {
        if let snapshot = entry.snapshot, snapshot.isStale(at: entry.date) {
            MessageView(text: "Not updated since \(snapshot.writtenAt.formatted(date: .omitted, time: .shortened)). Is Ccdad running?")
        } else if let live = entry.snapshot?.live {
            switch family {
            case .systemMedium:
                HStack(alignment: .top, spacing: 16) {
                    LiveView(line: live, state: entry.snapshot?.state ?? .ok, now: entry.date)
                    if let others = entry.snapshot?.others, !others.isEmpty {
                        Divider()
                        OthersView(lines: others)
                    }
                }
            default:
                LiveView(line: live, state: entry.snapshot?.state ?? .ok, now: entry.date)
            }
        } else {
            MessageView(text: entry.snapshot?.problem ?? "Open Ccdad to start the widget.")
        }
    }
}

struct MessageView: View {
    let text: String

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("ccdad").font(.headline)
            Text(text)
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct LiveView: View {
    let line: WidgetSnapshot.Line
    let state: TrayState
    let now: Date

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Text(line.name)
                .font(.headline)
                .lineLimit(1)
                .truncationMode(.middle)
            Text(WindowName.display(line.window))
                .font(.caption)
                .foregroundStyle(.secondary)
            Spacer(minLength: 0)
            Text(Percent.display(line.utilizationPct))
                .font(.system(.largeTitle, design: .rounded).weight(.semibold))
                .foregroundStyle(state == .warn || state == .error ? Color.orange : Color.primary)
            if let pct = line.utilizationPct {
                ProgressView(value: min(max(pct, 0), 100), total: 100)
            }
            if let reset = line.resetsAt, reset > now {
                (Text("resets in ") + Text(reset, style: .relative))
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct OthersView: View {
    let lines: [WidgetSnapshot.Line]

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Next up").font(.caption).foregroundStyle(.secondary)
            ForEach(lines, id: \.id) { line in
                HStack {
                    Text(line.name).font(.caption).lineLimit(1).truncationMode(.middle)
                    Spacer(minLength: 4)
                    Text(Percent.display(line.utilizationPct)).font(.caption.monospacedDigit())
                }
            }
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
