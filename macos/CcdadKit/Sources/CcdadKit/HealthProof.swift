import CryptoKit
import Foundation

/// The liveness proof /v1/health answers with: hex HMAC-SHA256 of a label and
/// the client's nonce, keyed by the token. Only a holder of the token can
/// compute it, so an answer carrying it comes from the daemon that wrote
/// api.json and not from whatever has taken its port since.
///
/// This is the second spelling of internal/localapi's proof (the first is
/// Go). Both are pinned to one vector, in this package's tests and in
/// localapi's TestProofVectorSharedWithTheMacApp, so neither can drift alone.
public enum HealthProof {
    /// proofLabel in internal/localapi/server.go.
    public static let label = "ccdad-localapi-health\u{0}"

    public static func proof(token: String, nonce: String) -> String {
        let key = SymmetricKey(data: Data(token.utf8))
        let mac = HMAC<SHA256>.authenticationCode(for: Data((label + nonce).utf8), using: key)
        return mac.map { String(format: "%02x", $0) }.joined()
    }

    /// A fresh 128-bit nonce in hex, the length localapi.Probe sends.
    public static func nonce() -> String {
        var g = SystemRandomNumberGenerator()
        return (0..<16).map { _ in String(format: "%02x", UInt8.random(in: 0...255, using: &g)) }.joined()
    }

    /// Constant-time comparison of two proofs.
    public static func matches(_ a: String, _ b: String) -> Bool {
        let x = Array(a.utf8), y = Array(b.utf8)
        guard x.count == y.count else { return false }
        var diff: UInt8 = 0
        for i in 0..<x.count { diff |= x[i] ^ y[i] }
        return diff == 0
    }
}
