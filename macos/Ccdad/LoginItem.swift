import AppKit
import ServiceManagement

/// Launch at login, through SMAppService: the app registers itself, and the
/// user can see and remove it in System Settings > General > Login Items.
enum LoginItem {
    static var isEnabled: Bool { SMAppService.mainApp.status == .enabled }

    static func toggle() {
        do {
            if isEnabled {
                try SMAppService.mainApp.unregister()
            } else {
                try SMAppService.mainApp.register()
            }
        } catch {
            let alert = NSAlert()
            alert.messageText = "Launch at Login could not be changed"
            alert.informativeText = error.localizedDescription
            if SMAppService.mainApp.status == .requiresApproval {
                alert.informativeText += "\n\nApprove Ccdad in System Settings > General > Login Items."
                SMAppService.openSystemSettingsLoginItems()
            }
            NSApp.activate(ignoringOtherApps: true)
            alert.runModal()
        }
    }
}
