import AppKit

// A menu-bar app: no Dock icon (LSUIElement), one status item, and windows
// only when asked for. Top-level code runs on the main thread.
MainActor.assumeIsolated {
    let app = NSApplication.shared
    let delegate = AppDelegate()
    app.delegate = delegate
    app.run()
}
