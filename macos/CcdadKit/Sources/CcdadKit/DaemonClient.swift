import Foundation

/// The app's one reader of the daemon's local API: read api.json, make the
/// daemon prove it holds the token (/v1/health with a fresh nonce, sent
/// WITHOUT the token), and only then send the token for /v1/view.
///
/// It is internal/localapi.Probe plus one authorised GET, and deliberately no
/// more. The screens themselves come from `ccdad app-url`, not from here.
public final class DaemonClient: Sendable {
    public let discoveryURL: URL
    private let session: URLSession

    public init(discoveryURL: URL) {
        self.discoveryURL = discoveryURL
        let config = URLSessionConfiguration.ephemeral
        config.timeoutIntervalForRequest = 5
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        config.connectionProxyDictionary = [:]
        session = URLSession(configuration: config, delegate: NoRedirects(), delegateQueue: nil)
    }

    public enum Failure: Error, CustomStringConvertible {
        case discovery(Discovery.Failure)
        case unreachable(String)
        case status(String, Int)
        case notHealth
        case badProof
        case wrongPID(Int, Int)
        case badView(String)

        public var description: String {
            switch self {
            case .discovery(let f): return f.description
            case .unreachable(let why): return "the daemon's local API did not answer: \(why)"
            case .status(let path, let code): return "\(path) answered HTTP \(code)"
            case .notHealth: return "the recorded port answered something that is not a health document"
            case .badProof: return "the recorded port could not prove it holds the token api.json records"
            case .wrongPID(let got, let want): return "the recorded port is served by pid \(got), not the pid \(want) api.json records"
            case .badView(let why): return "/v1/view answered a document this app cannot read: \(why)"
            }
        }
    }

    private struct Health: Decodable {
        let pid: Int
        let proof: String?
    }

    /// Reads api.json and proves the daemon behind it is the one that wrote it.
    public func verifiedDiscovery() async throws -> Discovery {
        let d: Discovery
        do {
            d = try Discovery.load(from: discoveryURL)
        } catch let f as Discovery.Failure {
            throw Failure.discovery(f)
        }
        let nonce = HealthProof.nonce()
        let req = URLRequest(url: URL(string: "\(d.baseURL.absoluteString)/v1/health?nonce=\(nonce)")!)
        let data = try await get(req, path: "/v1/health")
        guard let health = try? JSONDecoder().decode(Health.self, from: data) else {
            throw Failure.notHealth
        }
        guard HealthProof.matches(health.proof ?? "", HealthProof.proof(token: d.token, nonce: nonce)) else {
            throw Failure.badProof
        }
        guard health.pid == d.pid else {
            throw Failure.wrongPID(health.pid, d.pid)
        }
        return d
    }

    /// One proven read of /v1/view.
    public func view() async throws -> ViewDocument {
        let d = try await verifiedDiscovery()
        var req = URLRequest(url: URL(string: "\(d.baseURL.absoluteString)/v1/view")!)
        req.setValue("Bearer \(d.token)", forHTTPHeaderField: "Authorization")
        let data = try await get(req, path: "/v1/view")
        do {
            return try ViewDocument.decode(data)
        } catch {
            throw Failure.badView(String(describing: error))
        }
    }

    private func get(_ req: URLRequest, path: String) async throws -> Data {
        let data: Data, resp: URLResponse
        do {
            (data, resp) = try await session.data(for: req)
        } catch {
            throw Failure.unreachable(error.localizedDescription)
        }
        let code = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard code == 200 else { throw Failure.status(path, code) }
        return data
    }
}

/// A redirect would carry the request somewhere api.json did not name.
private final class NoRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}
