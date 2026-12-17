import Foundation

/// The App Group container the app writes the widget's snapshot into and the
/// widget reads it from. The group identifier is not in the source: it comes
/// from the build (CCDAD_APP_GROUP in macos/Local.xcconfig), through the
/// Info.plist key both targets carry.
public enum AppGroup {
    public static let infoKey = "CcdadAppGroup"

    public static func container(bundle: Bundle = .main) -> URL? {
        guard let group = bundle.object(forInfoDictionaryKey: infoKey) as? String, !group.isEmpty else {
            return nil
        }
        return FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: group)
    }
}
