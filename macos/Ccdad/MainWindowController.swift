import AppKit

/// The full ccdad screen in an ordinary window.
@MainActor
final class MainWindowController: NSWindowController, NSWindowDelegate {
    private let panel: WebPanel

    init(ccdad: CcdadCommand) {
        panel = WebPanel(ccdad: ccdad, mini: false, size: NSSize(width: 1100, height: 720))
        let window = NSWindow(contentViewController: panel)
        window.title = "ccdad"
        window.styleMask = [.titled, .closable, .miniaturizable, .resizable]
        window.setContentSize(NSSize(width: 1100, height: 720))
        window.isReleasedWhenClosed = false
        // Centred once, then wherever the user last left it.
        if !window.setFrameUsingName("CcdadMainWindow") {
            window.center()
        }
        window.setFrameAutosaveName("CcdadMainWindow")
        super.init(window: window)
        window.delegate = self
    }

    required init?(coder: NSCoder) { fatalError("not used") }

    func present() {
        panel.reload()
        // A menu-bar app has no Dock icon to bring forward, so it activates
        // itself; otherwise the window opens behind whatever has focus.
        NSApp.activate(ignoringOtherApps: true)
        showWindow(nil)
        window?.makeKeyAndOrderFront(nil)
    }
}
