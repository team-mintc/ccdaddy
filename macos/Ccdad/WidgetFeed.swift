import Foundation
import CcdadKit
import WidgetKit

/// Writes the widget's snapshot into the App Group container and asks
/// WidgetKit to reload only when the snapshot actually changed.
struct WidgetFeed {
    func publish(_ snapshot: WidgetSnapshot) {
        guard let dir = AppGroup.container() else { return }
        do {
            if try snapshot.write(into: dir) {
                WidgetCenter.shared.reloadAllTimelines()
            }
        } catch {
            NSLog("ccdad: writing the widget snapshot failed: %@", String(describing: error))
        }
    }
}
