import Foundation
import CcdadKit

/// Where the app looks for the daemon. A release build always reads the
/// user's own store. A debug build also accepts `--api-json <path>`, which
/// points both this app's client and the bundled ccdad (through CCDAD_HOME)
/// at another store, so the app can be exercised against a stub daemon
/// without going near the real one. Beside it, `--show-popover` opens the
/// popover at launch and `--snapshot <png>` writes the popover's screen to a
/// file once it has drawn, so the app can be looked at without a click and
/// without screen-recording rights.
struct LaunchConfig {
    let discoveryURL: URL
    /// Extra environment for the bundled ccdad. Empty in a release build.
    let ccdadEnvironment: [String: String]
    /// Open the popover as soon as the app starts. Always false in a release
    /// build.
    var showPopover = false
    /// Where to write the popover's screen once loaded. Always nil in a
    /// release build.
    var snapshotURL: URL?

    static func fromProcess() -> LaunchConfig {
        #if DEBUG
        let args = CommandLine.arguments
        if let i = args.firstIndex(of: "--api-json"), i + 1 < args.count {
            let file = URL(fileURLWithPath: args[i + 1]).standardizedFileURL
            // The bundled ccdad finds api.json by store directory, not by file,
            // so a path whose basename is something else would point the two
            // readers at different files.
            guard file.lastPathComponent == Discovery.fileName else {
                FileHandle.standardError.write(Data("--api-json must name a file called \(Discovery.fileName)\n".utf8))
                exit(2)
            }
            let store = file.deletingLastPathComponent()
            var snapshot: URL?
            if let j = args.firstIndex(of: "--snapshot"), j + 1 < args.count {
                snapshot = URL(fileURLWithPath: args[j + 1])
            }
            return LaunchConfig(discoveryURL: file, ccdadEnvironment: ["CCDAD_HOME": store.path],
                                showPopover: args.contains("--show-popover") || snapshot != nil,
                                snapshotURL: snapshot)
        }
        #endif
        let store = Discovery.storeDirectory()
        return LaunchConfig(discoveryURL: store.appendingPathComponent(Discovery.fileName), ccdadEnvironment: [:])
    }
}
