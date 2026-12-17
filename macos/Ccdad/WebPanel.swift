import AppKit
import WebKit

/// A view controller that shows one ccdad screen: it asks the bundled ccdad
/// for the URL and loads it in a WKWebView. When there is no URL to load (no
/// daemon, no bundled binary) it says why in plain text instead.
@MainActor
final class WebPanel: NSViewController, WKNavigationDelegate {
    private let ccdad: CcdadCommand
    private let mini: Bool
    private let size: NSSize
    private var web: WKWebView!
    private var message: NSTextField!
    /// The origin app-url named. Only it is shown inside the app.
    private var origin: (scheme: String, host: String, port: Int)?
    private var loading: Task<Void, Never>?
    /// Debug builds only: where to write the screen once it has drawn.
    var snapshotURL: URL?

    init(ccdad: CcdadCommand, mini: Bool, size: NSSize) {
        self.ccdad = ccdad
        self.mini = mini
        self.size = size
        super.init(nibName: nil, bundle: nil)
    }

    required init?(coder: NSCoder) { fatalError("not used") }

    override func loadView() {
        let root = NSView(frame: NSRect(origin: .zero, size: size))
        let config = WKWebViewConfiguration()
        // Nothing the screen stores outlives the app: its session is a cookie
        // the page trades the URL's one-time token for, every time.
        config.websiteDataStore = .nonPersistent()
        web = WKWebView(frame: root.bounds, configuration: config)
        web.autoresizingMask = [.width, .height]
        web.navigationDelegate = self
        message = NSTextField(wrappingLabelWithString: "")
        message.alignment = .center
        message.textColor = .secondaryLabelColor
        message.translatesAutoresizingMaskIntoConstraints = false
        message.isHidden = true
        root.addSubview(web)
        root.addSubview(message)
        NSLayoutConstraint.activate([
            message.centerYAnchor.constraint(equalTo: root.centerYAnchor),
            message.leadingAnchor.constraint(equalTo: root.leadingAnchor, constant: 24),
            message.trailingAnchor.constraint(equalTo: root.trailingAnchor, constant: -24),
        ])
        view = root
        preferredContentSize = size
    }

    /// Asks for a fresh URL and loads it. Each URL carries a one-time token,
    /// so a reload always starts here rather than at the last URL, and a
    /// reload that overtakes an earlier one cancels it.
    func reload() {
        _ = view
        loading?.cancel()
        loading = Task {
            do {
                let url = try await ccdad.appURL(mini: mini)
                guard !Task.isCancelled else { return }
                origin = (url.scheme ?? "", url.host ?? "", url.port ?? 80)
                show(nil)
                web.load(URLRequest(url: url))
            } catch {
                guard !Task.isCancelled else { return }
                show(String(describing: error))
            }
        }
    }

    private func show(_ text: String?) {
        message.stringValue = text ?? ""
        message.isHidden = text == nil
        web.isHidden = text != nil
        if text != nil { writeSnapshot() }
    }

    private func sameOrigin(_ url: URL) -> Bool {
        guard let origin else { return false }
        return url.scheme == origin.scheme && url.host == origin.host && (url.port ?? 80) == origin.port
    }

    // The screen's own origin stays inside the app. A link the user clicks to
    // an http(s) page elsewhere opens in their browser. Anything else -- a
    // redirect, a frame, another scheme, another port on this machine -- is
    // refused.
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction,
                 decisionHandler: @escaping @MainActor (WKNavigationActionPolicy) -> Void) {
        guard let url = action.request.url else { return decisionHandler(.cancel) }
        if sameOrigin(url) || url.absoluteString == "about:blank" {
            return decisionHandler(.allow)
        }
        if action.navigationType == .linkActivated, action.targetFrame?.isMainFrame ?? true,
           url.scheme == "https" || url.scheme == "http" {
            NSWorkspace.shared.open(url)
        }
        decisionHandler(.cancel)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        show("The ccdad screen did not load: \(error.localizedDescription)")
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        // The page draws from /v1/view after it loads; give it a moment.
        if snapshotURL != nil {
            DispatchQueue.main.asyncAfter(deadline: .now() + 2) { [weak self] in self?.writeSnapshot() }
        }
    }

    /// Writes what the panel shows to snapshotURL, once.
    private func writeSnapshot() {
        guard let url = snapshotURL else { return }
        snapshotURL = nil
        let done: (NSImage?) -> Void = { image in
            guard let tiff = image?.tiffRepresentation, let rep = NSBitmapImageRep(data: tiff),
                  let png = rep.representation(using: .png, properties: [:]) else {
                NSLog("ccdad: snapshot failed")
                return
            }
            try? png.write(to: url)
            NSLog("ccdad: snapshot written to %@", url.path)
        }
        if web.isHidden {
            guard let rep = view.bitmapImageRepForCachingDisplay(in: view.bounds) else { return done(nil) }
            view.cacheDisplay(in: view.bounds, to: rep)
            let image = NSImage(size: view.bounds.size)
            image.addRepresentation(rep)
            done(image)
        } else {
            web.takeSnapshot(with: nil) { image, _ in done(image) }
        }
    }
}
