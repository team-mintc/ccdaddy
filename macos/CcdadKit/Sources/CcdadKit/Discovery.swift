import Foundation

/// The daemon's api.json: where its local API listens and the token it
/// expects. The Go side is internal/localapi.Discovery; this reads the same
/// file and applies the same checks as localapi.ReadDiscovery.
public struct Discovery: Equatable, Sendable {
    /// The one schema this build reads (localapi.SchemaVersion).
    public static let schemaVersion = 1
    /// api.json's basename in the store (daemon.APIFileName).
    public static let fileName = "api.json"

    public let port: Int
    public let token: String
    /// The daemon that wrote the file. It identifies, and it is never
    /// liveness evidence: a pid can be reused. The health proof is.
    public let pid: Int

    public init(port: Int, token: String, pid: Int) {
        self.port = port
        self.token = token
        self.pid = pid
    }

    public var baseURL: URL { URL(string: "http://127.0.0.1:\(port)")! }

    public enum Failure: Error, Equatable, CustomStringConvertible {
        case missing
        case unreadable(String)
        case schema(Int)
        case unusable

        public var description: String {
            switch self {
            case .missing:
                return "\(Discovery.fileName) does not exist: no daemon with a local API is running"
            case .unreadable(let why):
                return "\(Discovery.fileName) cannot be read: \(why)"
            case .schema(let v):
                return "\(Discovery.fileName) has schema version \(v), this app reads \(Discovery.schemaVersion)"
            case .unusable:
                return "\(Discovery.fileName) has no usable port and token"
            }
        }
    }

    private struct Wire: Decodable {
        let schemaVersion: Int
        let port: Int
        let token: String
        let pid: Int
    }

    /// Parses api.json's bytes.
    public static func parse(_ data: Data) throws -> Discovery {
        let wire: Wire
        do {
            wire = try JSONDecoder().decode(Wire.self, from: data)
        } catch {
            throw Failure.unreadable(String(describing: error))
        }
        guard wire.schemaVersion == schemaVersion else { throw Failure.schema(wire.schemaVersion) }
        guard (1...65535).contains(wire.port), !wire.token.isEmpty else { throw Failure.unusable }
        return Discovery(port: wire.port, token: wire.token, pid: wire.pid)
    }

    /// Reads api.json at url.
    public static func load(from url: URL) throws -> Discovery {
        let data: Data
        do {
            data = try Data(contentsOf: url)
        } catch let error as CocoaError where error.code == .fileReadNoSuchFile {
            throw Failure.missing
        } catch {
            throw Failure.unreadable(error.localizedDescription)
        }
        return try parse(data)
    }

    /// The store ccdad uses: $CCDAD_HOME when set, else ~/.ccdad
    /// (ccpath.StoreHome).
    public static func storeDirectory(environment: [String: String] = ProcessInfo.processInfo.environment) -> URL {
        if let home = environment["CCDAD_HOME"], !home.isEmpty {
            return URL(fileURLWithPath: home, isDirectory: true)
        }
        return FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent(".ccdad", isDirectory: true)
    }
}
