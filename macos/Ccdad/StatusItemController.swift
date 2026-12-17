import AppKit
import CcdadKit

/// The menu-bar item. A click opens the compact screen in a popover; a
/// right-click (or Control-click) opens the menu.
@MainActor
final class StatusItemController: NSObject, NSMenuDelegate {
    private let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    private let popover = NSPopover()
    private let panel: WebPanel
    private let ccdad: CcdadCommand
    private let menu = NSMenu()
    private let loginItem = NSMenuItem(title: "Launch at Login", action: #selector(toggleLogin), keyEquivalent: "")
    private var window: MainWindowController?

    init(ccdad: CcdadCommand, snapshotURL: URL? = nil) {
        self.ccdad = ccdad
        panel = WebPanel(ccdad: ccdad, mini: true, size: NSSize(width: 360, height: 480))
        panel.snapshotURL = snapshotURL
        super.init()

        popover.contentViewController = panel
        popover.behavior = .transient

        let open = NSMenuItem(title: "Open ccdad", action: #selector(openWindow), keyEquivalent: "o")
        let quit = NSMenuItem(title: "Quit Ccdad", action: #selector(NSApplication.terminate(_:)), keyEquivalent: "q")
        for entry in [open, loginItem] { entry.target = self }
        menu.items = [open, loginItem, .separator(), quit]
        menu.delegate = self

        if let button = item.button {
            button.target = self
            button.action = #selector(clicked)
            button.sendAction(on: [.leftMouseUp, .rightMouseUp])
        }
        show(.error)
    }

    func show(_ state: TrayState) {
        item.button?.image = TrayImages.image(for: state)
        item.button?.toolTip = "ccdad: \(state.rawValue)"
    }

    /// Debug builds only: writes the menu-bar button as it is drawn now.
    func writeIconSnapshot(to url: URL) {
        guard let button = item.button, let rep = button.bitmapImageRepForCachingDisplay(in: button.bounds) else { return }
        button.cacheDisplay(in: button.bounds, to: rep)
        try? rep.representation(using: .png, properties: [:])?.write(to: url)
    }

    @objc private func clicked() {
        let event = NSApp.currentEvent
        if event?.type == .rightMouseUp || event?.modifierFlags.contains(.control) == true {
            // Shown for this click only, so a left click keeps its own action.
            item.menu = menu
            item.button?.performClick(nil)
            item.menu = nil
            return
        }
        togglePopover()
    }

    private func togglePopover() {
        if popover.isShown {
            popover.performClose(nil)
            return
        }
        openPopover()
    }

    /// Opens the popover. pinned keeps it open when the app loses focus,
    /// which only the debug --show-popover launch asks for.
    func openPopover(pinned: Bool = false) {
        guard let button = item.button, !popover.isShown else { return }
        popover.behavior = pinned ? .applicationDefined : .transient
        panel.reload()
        popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        popover.contentViewController?.view.window?.makeKey()
    }

    @objc func openWindow() {
        if window == nil {
            window = MainWindowController(ccdad: ccdad)
        }
        window?.present()
    }

    @objc private func toggleLogin() {
        LoginItem.toggle()
    }

    func menuNeedsUpdate(_ menu: NSMenu) {
        loginItem.state = LoginItem.isEnabled ? .on : .off
    }
}
