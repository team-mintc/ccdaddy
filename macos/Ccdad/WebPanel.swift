import AppKit
import CcdadKit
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
    private var titleObservation: NSKeyValueObservation?
    private var reopenTrigger = ReopenTrigger()
    /// Failed attempts in a row: app-url runs and page loads that failed, and
    /// reopen requests that came back soon after the last one (the page
    /// loaded but could not start its session). Drives Backoff.
    private var reopenFailures = 0
    private var lastReopen: Date?
    /// A reopen that comes within this long of the previous one counts as
    /// the previous one failing.
    private static let reopenSettle: TimeInterval = 120
    /// The screen to load once about:blank has, and that about:blank load:
    /// see show(url:).
    private var pendingURL: URL?
    private var blankNavigation: WKNavigation?
    /// An attempt that was skipped or given up because nobody could see the
    /// panel. The panel owes a reload the next time its window shows; a
    /// popover that opens reloads anyway, but a window that comes back from
    /// the Dock does not.
    private var reloadOwed = false
    private var occlusionObserver: NSObjectProtocol?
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
        // Nothing the screen stores outlives the app. Its session lives in the
        // page's memory, traded for the URL's token on every load.
        config.websiteDataStore = .nonPersistent()
        web = WKWebView(frame: root.bounds, configuration: config)
        web.autoresizingMask = [.width, .height]
        web.navigationDelegate = self
        // The screen sets its title to ScreenTitle.reopen when its session
        // ended or the daemon came back on a new port; the shell answers by
        // asking app-url for a fresh address.
        titleObservation = web.observe(\.title, options: [.new]) { [weak self] web, _ in
            let title = web.title
            MainActor.assumeIsolated {
                guard let self, self.reopenTrigger.observe(title) else { return }
                self.reopen()
            }
        }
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
        occlusionObserver = NotificationCenter.default.addObserver(
            forName: NSWindow.didChangeOcclusionStateNotification, object: nil, queue: .main
        ) { [weak self] note in
            let window = note.object as? NSWindow
            MainActor.assumeIsolated {
                guard let self, window != nil, window === self.view.window else { return }
                self.windowVisibilityChanged()
            }
        }
    }

    /// Whether somebody can see the panel. A miniaturized window counts as
    /// hidden.
    private var visible: Bool {
        guard let window = view.window else { return false }
        return window.isVisible && !window.isMiniaturized
    }

    private func windowVisibilityChanged() {
        guard reloadOwed, visible else { return }
        reload()
    }

    /// Asks for a fresh URL and loads it. Each URL carries a one-time token,
    /// so a reload always starts here rather than at the last URL, and a
    /// reload that overtakes an earlier one cancels it. Like a reopen, it
    /// keeps trying while it fails: a reload that overtook a retrying reopen
    /// must not leave the panel on an error for good.
    func reload() {
        reopenFailures = 0
        lastReopen = nil
        load()
    }

    /// The screen asked to be reopened: fetch a fresh URL, and keep trying
    /// with Backoff while it fails (a daemon restarting takes a moment to
    /// publish its new address).
    private func reopen() {
        guard visible else {
            reloadOwed = true
            return
        }
        NSLog("ccdad: the screen asked to be reopened")
        let now = Date()
        if let last = lastReopen, now.timeIntervalSince(last) < Self.reopenSettle {
            reopenFailures += 1
        } else {
            reopenFailures = 0
        }
        lastReopen = now
        load()
    }

    /// One more attempt after a failed one, with Backoff, but only while
    /// somebody can see the panel; otherwise the panel owes a reload for
    /// when it shows again.
    private func retry() {
        reopenFailures += 1
        guard visible else {
            reloadOwed = true
            return
        }
        load()
    }

    private func load() {
        _ = view
        reloadOwed = false
        loading?.cancel()
        loading = Task {
            let wait = Backoff.delay(afterFailures: reopenFailures)
            if wait > 0 {
                try? await Task.sleep(nanoseconds: UInt64(wait * 1_000_000_000))
                guard !Task.isCancelled else { return }
                guard visible else {
                    reloadOwed = true
                    return
                }
            }
            guard !Task.isCancelled else { return }
            do {
                let url = try await ccdad.appURL(mini: mini)
                guard !Task.isCancelled else { return }
                origin = (url.scheme ?? "", url.host ?? "", url.port ?? 80)
                show(nil)
                show(url: url)
            } catch {
                guard !Task.isCancelled else { return }
                show(String(describing: error))
                retry()
            }
        }
    }

    /// Loads url as a new document. A fresh URL from the same daemon differs
    /// from the page on screen only in its fragment (the page drops the
    /// token from its address once it has used it), and WebKit treats such
    /// a load as a jump within the page, which would not start it again. So
    /// that case goes through about:blank first. While that detour is under
    /// way the committed document is still the old screen (web.url already
    /// names about:blank), so a second URL only replaces the one waiting.
    private func show(url: URL) {
        if blankNavigation != nil {
            pendingURL = url
            return
        }
        var current = web.url.flatMap { URLComponents(url: $0, resolvingAgainstBaseURL: false) }
        var next = URLComponents(url: url, resolvingAgainstBaseURL: false)
        current?.fragment = nil
        next?.fragment = nil
        if current != nil, current == next {
            pendingURL = url
            blankNavigation = web.load(URLRequest(url: URL(string: "about:blank")!))
        } else {
            pendingURL = nil
            web.load(URLRequest(url: url))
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
        failed(navigation, error)
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        failed(navigation, error)
    }

    /// A load that failed is retried like a failed app-url run. A load that
    /// was cancelled was overtaken by a newer one, which is still under way:
    /// saying it failed would hide the screen that newer load brings.
    private func failed(_ navigation: WKNavigation!, _ error: Error) {
        if navigation === blankNavigation {
            blankNavigation = nil
            pendingURL = nil
        }
        let ns = error as NSError
        if ns.domain == NSURLErrorDomain, ns.code == NSURLErrorCancelled { return }
        show("The ccdad screen did not load: \(error.localizedDescription)")
        retry()
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        if navigation === blankNavigation {
            blankNavigation = nil
            if let url = pendingURL {
                pendingURL = nil
                webView.load(URLRequest(url: url))
            }
            return
        }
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
