import Foundation

public struct Counts: Equatable, Sendable {
    public let unread: Int
    public let attention: Int
    public init(unread: Int = 0, attention: Int = 0) {
        self.unread = unread
        self.attention = attention
    }

    // Multiple windows can report the same sidebar.
    public static func total(_ windows: [(URL, Counts)], useUnread: Bool) -> Int {
        var counts: [URL: Int] = [:]
        for (url, value) in windows {
            counts[url] = max(counts[url, default: 0], useUnread ? value.unread : value.attention)
        }
        return counts.values.reduce(0, +)
    }
}

public enum DesktopMessage: Equatable {
    case permission
    case badge(Counts)
    case notify(title: String, body: String, url: URL, tag: String)

    public init?(_ payload: Any, server: URL) {
        guard let message = payload as? [String: Any],
              let type = message["type"] as? String else { return nil }
        switch type {
        case "permission":
            self = .permission
        case "badge":
            func count(_ key: String) -> Int? {
                guard let number = message[key] as? NSNumber,
                      CFGetTypeID(number) != CFBooleanGetTypeID(),
                      let n = number as? Int, (0...999999).contains(n) else { return nil }
                return n
            }
            guard let unread = count("unread"), let attention = count("attention") else { return nil }
            self = .badge(Counts(unread: unread, attention: attention))
        case "notify":
            guard let title = message["title"] as? String, !title.isEmpty,
                  let address = (message["url"] ?? "") as? String,
                  let url = URL(string: address, relativeTo: server)?.absoluteURL,
                  let origin = Origin(url), origin == Origin(server) else { return nil }
            self = .notify(title: String(title.prefix(200)),
                           body: String((message["body"] as? String ?? "").prefix(1000)),
                           url: url, tag: String((message["tag"] as? String ?? "").prefix(256)))
        default:
            return nil
        }
    }
}
