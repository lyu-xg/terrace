import AppKit
import WebKit
import TerraceDesktopCore

@MainActor
final class Browser: NSObject, NSWindowDelegate {
    unowned let app: App
    let id = UUID()
    let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 1200, height: 800),
                          styleMask: [.titled, .resizable, .closable, .miniaturizable],
                          backing: .buffered, defer: false)
    var profile: Profile
    var web: WKWebView!
    var counts = Counts() { didSet { app.updateBadge() } }
    private let picker = NSPopUpButton()
    private let layout = NSStackView()

    init(app: App, profile: Profile, configuration: WKWebViewConfiguration?) {
        self.app = app
        self.profile = profile
        super.init()
        window.isReleasedWhenClosed = false
        window.delegate = self
        window.minSize = NSSize(width: 610, height: 420)
        window.center()
        let frames = Set(app.browsers.map { $0.window.frameAutosaveName })
        let slot = (0...).first { !frames.contains("Terrace-\($0)") }!
        window.setFrameAutosaveName("Terrace-\(slot)")
        if let previous = app.current?.window, previous.frame == window.frame {
            window.setFrameOrigin(NSPoint(x: previous.frame.minX + 24, y: previous.frame.minY - 24))
        }
        picker.autoenablesItems = false
        picker.target = self
        picker.action = #selector(choose)
        picker.widthAnchor.constraint(equalToConstant: 220).isActive = true
        func control(_ icon: String, _ title: String, _ action: Selector) -> NSButton {
            let image = NSImage(systemSymbolName: icon, accessibilityDescription: title)!
            let button = NSButton(image: image, target: self, action: action)
            button.bezelStyle = .accessoryBarAction
            button.toolTip = title
            return button
        }
        let bar = NSStackView(views: [
            control("chevron.left", "Back", #selector(back)),
            control("chevron.right", "Forward", #selector(forward)),
            control("arrow.clockwise", "Reload", #selector(reload)), picker, NSView(),
            control("doc.on.doc", "Copy URL", #selector(copyURL)),
            control("safari", "Open in Browser", #selector(external))
        ])
        bar.edgeInsets = NSEdgeInsets(top: 6, left: 12, bottom: 6, right: 12)
        layout.orientation = .vertical
        layout.distribution = .fill
        layout.spacing = 0
        layout.alignment = .width
        layout.addArrangedSubview(bar)
        window.contentView = layout
        install(configuration ?? WKWebViewConfiguration())
    }

    private func install(_ config: WKWebViewConfiguration) {
        config.websiteDataStore = .default()
        let controller = WKUserContentController()
        config.userContentController = controller
        controller.addScriptMessageHandler(MessageHandler(self), contentWorld: .page, name: "terraceDesktop")
        web = WKWebView(frame: .zero, configuration: config)
        web.navigationDelegate = self
        web.uiDelegate = self
        web.isInspectable = true
        web.allowsBackForwardNavigationGestures = true
        layout.addArrangedSubview(web)
        updateScripts()
        refreshPicker()
        window.title = "Terrace — \(profile.name)"
    }

    func updateScripts() {
        let controller = web.configuration.userContentController
        controller.removeAllUserScripts()
        controller.addUserScript(WKUserScript(source: WebBridge.start(server: profile.url, permission: app.permission),
                                               injectionTime: .atDocumentStart, forMainFrameOnly: true))
        controller.addUserScript(WKUserScript(source: WebBridge.end(server: profile.url),
                                               injectionTime: .atDocumentEnd, forMainFrameOnly: true))
        if let url = web.url, Origin(url) == Origin(profile.url) {
            web.evaluateJavaScript("window.__terracePermission?.('\(app.permission)')")
        }
    }

    func replace(with profile: Profile) {
        web.stopLoading()
        web.removeFromSuperview()
        self.profile = profile
        counts = Counts()
        install(WKWebViewConfiguration())
        load(profile.url)
    }

    func load(_ url: URL) { web.load(URLRequest(url: url)) }
    func refreshPicker() {
        picker.removeAllItems()
        for item in app.profiles.items {
            picker.menu?.addItem(withTitle: item.name, action: nil, keyEquivalent: "")
        }
        if let index = app.profiles.items.firstIndex(where: { $0.id == profile.id }) {
            picker.selectItem(at: index)
        } else {
            picker.addItem(withTitle: profile.name + " (Temporary)")
            picker.selectItem(at: picker.numberOfItems - 1)
        }
    }

    @objc private func choose() {
        let index = picker.indexOfSelectedItem
        if app.profiles.items.indices.contains(index) { app.switchTo(app.profiles.items[index]) }
    }
    @objc private func back() { web.goBack() }
    @objc private func forward() { web.goForward() }
    @objc func reload() {
        if web.url == nil { load(profile.url) } else { web.reload() }
    }
    @objc private func copyURL() {
        guard let url = web.url else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(url.absoluteString, forType: .string)
    }
    @objc private func external() {
        if let url = web.url, Origin(url) != nil { NSWorkspace.shared.open(url) }
    }

    func windowDidBecomeMain(_ notification: Notification) {
        app.browsers.removeAll { $0 === self }
        app.browsers.append(self)
        app.refreshMenus()
    }

    func windowWillClose(_ notification: Notification) {
        web.stopLoading()
        app.browsers.removeAll { $0 === self }
        app.refreshMenus()
    }
}

@MainActor
private final class MessageHandler: NSObject, WKScriptMessageHandlerWithReply {
    weak var browser: Browser?
    init(_ browser: Browser) { self.browser = browser }

    func userContentController(_ userContentController: WKUserContentController,
                               didReceive message: WKScriptMessage,
                               replyHandler: @escaping @MainActor @Sendable (Any?, String?) -> Void) {
        let source = message.frameInfo.securityOrigin
        guard let browser, message.webView === browser.web, message.frameInfo.isMainFrame,
              let origin = Origin(browser.profile.url),
              origin.matches(scheme: source.protocol, host: source.host, port: source.port),
              let payload = DesktopMessage(message.body, server: browser.profile.url) else {
            replyHandler(nil, "Invalid message or origin")
            return
        }
        switch payload {
        case .permission:
            Task {
                await browser.app.refreshPermission(request: true)
                replyHandler(browser.app.permission, nil)
            }
            return
        case .badge(let counts):
            browser.counts = counts
        case let .notify(title, body, url, tag):
            browser.app.notify(browser: browser, title: title, body: body, url: url, tag: tag)
        }
        replyHandler(true, nil)
    }
}
