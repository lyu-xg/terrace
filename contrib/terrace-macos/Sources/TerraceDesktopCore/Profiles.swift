import Foundation

public struct Profile: Codable, Equatable, Sendable {
    public let id: UUID
    public let name: String
    public let url: URL

    public init?(id: UUID = UUID(), name: String = "", address: String) {
        let text = address.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let url = URL(string: text, encodingInvalidCharacters: false),
              Origin(url) != nil, let host = url.host else { return nil }
        self.id = id
        self.url = url
        let label = name.trimmingCharacters(in: .whitespacesAndNewlines)
        self.name = label.isEmpty ? host : label
    }

    public static func overrideAddress(arguments: [String], environment: [String: String]) -> String? {
        if let index = arguments.firstIndex(of: "--url") {
            return arguments.dropFirst(index + 1).first ?? ""
        }
        return environment["TERRACE_DESKTOP_URL"]
    }
}

public struct Profiles: Codable {
    public private(set) var items: [Profile] = []
    public private(set) var activeID: UUID?
    public var active: Profile? { items.first { $0.id == activeID } ?? items.first }
    private static let key = "serverProfiles"

    public init(defaults: UserDefaults = .standard) {
        guard let data = defaults.data(forKey: Self.key),
              let saved = try? JSONDecoder().decode(Self.self, from: data) else { return }
        for item in saved.items where Origin(item.url) != nil { save(item) }
        if let id = saved.activeID { select(id) }
    }

    public func persist(in defaults: UserDefaults = .standard) {
        defaults.set(try? JSONEncoder().encode(self), forKey: Self.key)
    }

    public mutating func save(_ profile: Profile) {
        if let index = items.firstIndex(where: { $0.id == profile.id }) {
            items[index] = profile
        } else {
            items.append(profile)
        }
        if activeID == nil { activeID = profile.id }
    }

    public mutating func select(_ id: UUID) {
        if items.contains(where: { $0.id == id }) { activeID = id }
    }

    public mutating func remove(_ id: UUID) {
        items.removeAll { $0.id == id }
        if id == activeID { activeID = items.first?.id }
    }

    public mutating func move(_ id: UUID, by offset: Int) {
        guard let from = items.firstIndex(where: { $0.id == id }),
              items.indices.contains(from + offset) else { return }
        items.swapAt(from, from + offset)
    }
}
