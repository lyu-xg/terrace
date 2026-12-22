import Testing
import WebKit
import TerraceDesktopCore

@MainActor
private final class Page: NSObject, WKNavigationDelegate, WKScriptMessageHandlerWithReply {
    let server = URL(string: "https://terrace.example.com/app/")!
    var messages: [DesktopMessage] = []
    var observed: ((DesktopMessage) -> Void)?
    var finished: CheckedContinuation<Void, Error>?

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        finished?.resume()
        finished = nil
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        finished?.resume(throwing: error)
        finished = nil
    }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage,
                               replyHandler: @escaping @MainActor @Sendable (Any?, String?) -> Void) {
        let source = message.frameInfo.securityOrigin
        #expect(Origin(server)?.matches(scheme: source.protocol, host: source.host, port: source.port) == true)
        if let payload = DesktopMessage(message.body, server: server) {
            messages.append(payload)
            observed?(payload)
        }
        replyHandler("granted", nil)
    }

    func load(_ web: WKWebView, url: URL, html: String) async throws {
        try await withCheckedThrowingContinuation { continuation in
            finished = continuation
            web.loadSimulatedRequest(URLRequest(url: url), responseHTML: html)
        }
    }
}

@Test(.timeLimit(.minutes(1))) @MainActor
func webKitBridge() async throws {
    let page = Page()
    let config = WKWebViewConfiguration()
    config.websiteDataStore = .nonPersistent()
    let controller = config.userContentController
    controller.addScriptMessageHandler(page, contentWorld: .page, name: "terraceDesktop")
    // No network or operating system permission prompts. Only the socket
    // transport and the native reply are substituted in this page.
    let socket = "window.WebSocket = class extends EventTarget { static OPEN = 1; };"
    controller.addUserScript(WKUserScript(source: socket, injectionTime: .atDocumentStart, forMainFrameOnly: true))
    controller.addUserScript(WKUserScript(source: WebBridge.start(server: page.server, permission: "default"),
                                           injectionTime: .atDocumentStart, forMainFrameOnly: true))
    controller.addUserScript(WKUserScript(source: WebBridge.end(server: page.server),
                                           injectionTime: .atDocumentEnd, forMainFrameOnly: true))
    let web = WKWebView(frame: .zero, configuration: config)
    web.navigationDelegate = page
    try await page.load(web, url: page.server, html: """
        <title>(3) Terrace</title><aside id="sidebar">
        <span id="sidebar-tasks-badges"><span class="sidebar-tasks-attention">3</span></span>
        <div data-thread-id="t"><span class="unread-badge">2</span></div>
        <div data-thread-id="t"><span class="unread-badge">2</span></div></aside>
        """)
    let script = """
        if (window.terraceDesktop.version !== 1 || WebSocket.OPEN !== 1) return false;
        await Notification.requestPermission();
        if (Notification.permission !== "granted") return false;
        const socket = new WebSocket();
        const thread = {id: "t", project_id: "p", pending_request: {id: "r", source_message_id: "m"}};
        socket.dispatchEvent(new MessageEvent("message", {
          data: JSON.stringify({type: "thread.updated", data: {thread}})
        }));
        let clicked = false;
        const note = new Notification("Input", {body: "Example", tag: "terrace-r/m"});
        note.onclick = () => { clicked = true; note.close(); };
        return window.__terraceClick(note.tag) && clicked && !window.__terraceClick(note.tag);
        """
    let clicked: Bool = try await withCheckedThrowingContinuation { continuation in
        web.callAsyncJavaScript(script, arguments: [:], in: nil, in: .page) { result in
            continuation.resume(with: result.map { $0 as? Bool == true })
        }
    }
    #expect(clicked)
    #expect(page.messages.contains(.badge(Counts(unread: 2, attention: 3))))
    #expect(page.messages.contains(.notify(title: "Input", body: "Example",
        url: URL(string: "https://terrace.example.com/app/?project=p#thread/t")!, tag: "terrace-r/m")))
    await withCheckedContinuation { (continuation: CheckedContinuation<Void, Never>) in
        page.observed = { message in
            guard case .badge(let value) = message else { return }
            #expect(value == Counts())
            page.observed = nil
            continuation.resume()
        }
        web.evaluateJavaScript("document.querySelector('#sidebar').replaceChildren(); document.title = 'Terrace'")
    }
    try await page.load(web, url: page.server, html: "<title>(4) Terrace</title>")
    #expect(page.messages.last == .badge(Counts(attention: 4)))
    try await page.load(web, url: URL(string: "https://login.example.com/")!, html: "<title>Login</title>")
    let isolated = try await web.evaluateJavaScript("!window.terraceDesktop && !window.__terraceClick")
    #expect(isolated as? Bool == true)
}
