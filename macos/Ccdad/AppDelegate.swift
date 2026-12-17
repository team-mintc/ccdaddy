import AppKit
import CcdadKit

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    private var launch: LaunchConfig!
    private var statusItem: StatusItemController!
    private var poller: ViewPoller!
    private var launchedAtLogin = false
    private var launchedForURL = false
    /// A ccdad:// request that arrived during launch. A cold start's URL can
    /// come before applicationDidFinishLaunching or soon after it; either
    /// way it is held until the status item is laid out and then carried out
    /// in place of the launch's own default.
    private var pending: OpenRequest?
    private var launchSettled = false

    func applicationWillFinishLaunching(_ notification: Notification) {
        // The open-application event is current only while launching.
        launchedAtLogin = Self.launchedAsLoginItem()
        launchedForURL = Self.launchedForURL()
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

        // What the launch asked for. `ccdad app` opens a ccdad:// URL, which
        // arrives through application(_:open:) and wins;
        // a launch made to open that URL waits for it rather than opening the
        // window first; a login item launch asks for nothing and leaves only
        // the menu-bar icon; any other launch (the Finder, Launchpad) opens
        // the window.
        let opening: Opening
        if launch.showPopover {
            opening = .popover(pinned: true)
        } else if launchedAtLogin || launchedForURL {
            opening = .nothing
        } else {
            opening = .window
        }
        // After the status item has been laid out in the menu bar, so the
        // popover has somewhere to hang from.
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { [weak self] in
            guard let self else { return }
            launchSettled = true
            if let request = pending {
                pending = nil
                perform(request)
                return
            }
            switch opening {
            case .popover(let pinned): statusItem.openPopover(pinned: pinned)
            case .window: statusItem.openWindow()
            case .nothing: break
            }
        }
    }

    /// `ccdad app [--mini]`: ccdad://open?mode=full|mini, the one channel
    /// that reaches the app both when it starts and when it already runs.
    /// Anything else is ignored (OpenRequest is strict).
    func application(_ application: NSApplication, open urls: [URL]) {
        for url in urls {
            guard let request = OpenRequest.parse(url) else {
                NSLog("ccdad: ignored a URL that is not a ccdad open request")
                continue
            }
            if !launchSettled {
                pending = request
            } else {
                perform(request)
            }
        }
    }

    private func perform(_ request: OpenRequest) {
        // Asked for from a terminal or another app: come forward, or a
        // transient popover closes as soon as it opens.
        NSApp.activate(ignoringOtherApps: true)
        switch request {
        case .full: statusItem.openWindow()
        case .mini: statusItem.openPopover()
        }
    }

    /// Opening the app again from the Finder or Launchpad while it runs shows
    /// the full screen.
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

    /// Whether the launch event is the URL itself. Then the request is on
    /// its way and the launch's default would only open a second screen
    /// beside it if the URL came after the status item was laid out.
    private static func launchedForURL() -> Bool {
        guard let event = NSAppleEventManager.shared().currentAppleEvent else { return false }
        return event.eventClass == AEEventClass(kInternetEventClass) && event.eventID == AEEventID(kAEGetURL)
    }
}
