import Foundation

/// Runs the ccdad binary bundled at Contents/MacOS/ccdad. The app asks it for
/// exactly one thing: the screen URL (`ccdad app-url [--mini]`), which is the
/// single entry every desktop shell uses.
struct CcdadCommand {
    let launch: LaunchConfig

    enum Failure: Error, CustomStringConvertible {
        case notBundled
        case timedOut
        case failed(Int32, String)
        case noURL(String)

        var description: String {
            switch self {
            case .notBundled:
                return "This copy of Ccdad.app has no ccdad inside it (Contents/MacOS/ccdad). Build it with macos/build.sh."
            case .timedOut:
                return "ccdad app-url did not answer within \(Int(CcdadCommand.timeout)) seconds."
            case .failed(let code, let stderr):
                return stderr.isEmpty ? "ccdad app-url exited with status \(code)." : stderr
            case .noURL(let out):
                return "ccdad app-url printed something that is not a URL: \(out)"
            }
        }
    }

    /// app-url reads a file and makes one loopback request; anything still
    /// running after this long is stuck, and the popover says so instead of
    /// spinning.
    static let timeout: TimeInterval = 15

    var executable: URL? { Bundle.main.url(forAuxiliaryExecutable: "ccdad") }

    /// The full dashboard's URL, or the compact one for the popover.
    func appURL(mini: Bool) async throws -> URL {
        guard let exe = executable else { throw Failure.notBundled }
        let env = launch.ccdadEnvironment
        return try await withCheckedThrowingContinuation { cont in
            DispatchQueue.global(qos: .userInitiated).async {
                let p = Process()
                p.executableURL = exe
                p.arguments = mini ? ["app-url", "--mini"] : ["app-url"]
                p.environment = ProcessInfo.processInfo.environment.merging(env) { _, new in new }
                let out = Pipe(), err = Pipe()
                p.standardOutput = out
                p.standardError = err
                p.standardInput = FileHandle.nullDevice
                do {
                    try p.run()
                } catch {
                    cont.resume(throwing: error)
                    return
                }
                // Both pipes are drained at once: reading one to its end while
                // the child blocks writing a full other one would hang both.
                var stderr = Data()
                let drained = DispatchGroup()
                drained.enter()
                DispatchQueue.global().async {
                    stderr = err.fileHandleForReading.readDataToEndOfFile()
                    drained.leave()
                }
                let timedOut = Flag()
                let killer = DispatchWorkItem {
                    if p.isRunning {
                        timedOut.set()
                        p.terminate()
                    }
                }
                DispatchQueue.global().asyncAfter(deadline: .now() + CcdadCommand.timeout, execute: killer)
                let stdout = out.fileHandleForReading.readDataToEndOfFile()
                drained.wait()
                p.waitUntilExit()
                killer.cancel()
                let text = String(decoding: stdout, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
                if timedOut.isSet {
                    cont.resume(throwing: Failure.timedOut)
                    return
                }
                guard p.terminationStatus == 0 else {
                    let why = String(decoding: stderr, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
                    cont.resume(throwing: Failure.failed(p.terminationStatus, why))
                    return
                }
                guard let url = URL(string: text), url.scheme == "http", url.host == "127.0.0.1" || url.host == "localhost" else {
                    cont.resume(throwing: Failure.noURL(text))
                    return
                }
                cont.resume(returning: url)
            }
        }
    }
}

/// A flag one queue sets and another reads.
private final class Flag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false
    func set() { lock.lock(); value = true; lock.unlock() }
    var isSet: Bool { lock.lock(); defer { lock.unlock() }; return value }
}
