import AppKit
import CcdadKit

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    private var launch: LaunchConfig!
    private var statusItem: StatusItemController!
    private var poller: ViewPoller!
    private var launchedAtLogin = false

    func applicationWillFinishLaunching(_ notification: Notification) {
        // The open-application event is current only while launching.
        launchedAtLogin = Self.launchedAsLoginItem()
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        launch = LaunchConfig.fromProcess()
        let ccdad = CcdadCommand(launch: launch)
        statusItem = StatusItemController(ccdad: ccdad, snapshotURL: launch.snapshotURL)
        let iconSnapshot = launch.snapshotURL.map { $0.deletingPathExtension().appendingPathExtension("icon.png") }
        poller = ViewPoller(client: DaemonClient(discoveryURL: launch.discoveryURL), feed: WidgetFeed()) { [weak self] state in
            self?.statusItem.show(state)
            if let iconSnapshot { self?.statusItem.writeIconSnapshot(to: iconSnapshot) }
        }
        poller.start()

        // What the launch asked for. `ccdad app` runs `open -a Ccdad`, adding
        // `--args --mini` for the compact screen; a login item launch asks for
        // nothing and leaves only the menu-bar icon.
        let opening: Opening
        if launch.showPopover {
            opening = .popover(pinned: true)
        } else if CommandLine.arguments.contains("--mini") {
            opening = .popover(pinned: false)
        } else if launchedAtLogin {
            opening = .nothing
        } else {
            opening = .window
        }
        // After the status item has been laid out in the menu bar, so the
        // popover has somewhere to hang from.
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { [weak self] in
            guard let self else { return }
            switch opening {
            case .popover(let pinned): statusItem.openPopover(pinned: pinned)
            case .window: statusItem.openWindow()
            case .nothing: break
            }
        }
    }

    /// Opening the app again while it runs (`ccdad app`, the Finder, the
    /// Dock in Launchpad) shows the full screen. macOS does not pass a second
    /// `open`'s arguments to a running app, so `--mini` cannot be told apart
    /// here.
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        statusItem.openWindow()
        return false
    }

    private enum Opening {
        case nothing
        case window
        case popover(pinned: Bool)
    }

    /// Whether launchd started the app as a login item, which marks the
    /// launch's open-application event.
    private static func launchedAsLoginItem() -> Bool {
        guard let event = NSAppleEventManager.shared().currentAppleEvent,
              event.eventID == kAEOpenApplication else { return false }
        return event.paramDescriptor(forKeyword: keyAEPropData)?.enumCodeValue == keyAELaunchedAsLogInItem
    }
}
