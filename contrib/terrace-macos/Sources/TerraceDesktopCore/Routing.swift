import Foundation

public struct Origin: Equatable, Sendable {
    public let scheme: String
    public let host: String
    public let port: Int

    public init?(_ url: URL) {
        guard let scheme = url.scheme?.lowercased(), ["https", "http"].contains(scheme),
              let host = url.host?.lowercased(), !host.isEmpty, !host.contains("%"),
              url.user == nil, url.password == nil else { return nil }
        let port = url.port ?? (scheme == "https" ? 443 : 80)
        guard (1...65535).contains(port) else { return nil }
        self.scheme = scheme
        self.host = host
        self.port = port
    }

    public func matches(scheme: String, host: String, port: Int) -> Bool {
        self.scheme == scheme.lowercased() && self.host == host.lowercased()
            && self.port == (port == 0 ? (self.scheme == "https" ? 443 : 80) : port)
    }
}

public enum Route: Equatable {
    case webView, browser, newWindow, download, cancel

    public static func classify(server: URL, current: URL? = nil, url: URL, clicked: Bool, popup: Bool,
                                download: Bool = false) -> Self {
        let scheme = url.scheme?.lowercased()
        if scheme == "blob" { return download ? .download : (popup ? .newWindow : .webView) }
        if url.absoluteString == "about:blank" || url.absoluteString == "about:srcdoc" {
            return popup ? .newWindow : .webView
        }
        if clicked && ["mailto", "tel"].contains(scheme) { return .browser }
        guard let origin = Origin(url), let serverOrigin = Origin(server) else { return .cancel }
        if origin != serverOrigin {
            if popup { return .browser }
            // An identity gateway may link to another provider after the initial redirect.
            if let currentOrigin = current.flatMap(Origin.init), currentOrigin != serverOrigin {
                return .webView
            }
            return clicked ? .browser : .webView
        }
        let query = URLComponents(url: url, resolvingAgainstBaseURL: false)?.queryItems ?? []
        let attachment = query.contains { $0.name == "download" && $0.value == "1" }
        let library = url.lastPathComponent == "download"
            && !query.contains { $0.name == "inline" && $0.value == "1" }
        let export = url.path.contains("/api/threads/") && url.lastPathComponent == "export"
        if download || attachment || library || export { return .download }
        return popup ? .newWindow : .webView
    }
}

public enum DownloadName {
    public static func destination(in folder: URL, suggested: String,
                                   occupied: (URL) -> Bool) -> URL {
        let leaf = (suggested as NSString).lastPathComponent
        let name = leaf.isEmpty || leaf == "/" || leaf.hasPrefix(".") ? "Download" : leaf
        let ext = (name as NSString).pathExtension
        let stem = (name as NSString).deletingPathExtension
        var candidate = folder.appendingPathComponent(name)
        var n = 2
        while occupied(candidate) {
            let suffix = ext.isEmpty ? "" : "." + ext
            candidate = folder.appendingPathComponent("\(stem) \(n)\(suffix)")
            n += 1
        }
        return candidate
    }
}

public enum BridgeStatus: String, Sendable {
    case running = "Running", stopped = "Stopped", unavailable = "Unavailable"

    public init(output: String, exitCode: Int32) {
        guard exitCode == 0, let state = output.split(separator: "\n")
            .map({ $0.trimmingCharacters(in: .whitespaces) })
            .first(where: { $0.hasPrefix("state = ") }) else {
            self = .unavailable
            return
        }
        self = state == "state = running" ? .running : .stopped
    }
}
