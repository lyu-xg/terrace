import Foundation
import Testing
@testable import TerraceDesktopCore

private let server = URL(string: "https://terrace.example.com/")!

@Test func profilesAndLaunchOverrides() throws {
    let suite = UUID().uuidString
    let defaults = try #require(UserDefaults(suiteName: suite))
    defer { defaults.removePersistentDomain(forName: suite) }
    var profiles = Profiles(defaults: defaults)
    #expect(profiles.active == nil)
    let first = try #require(Profile(address: "  https://terrace.example.com/ "))
    let second = try #require(Profile(name: "Local", address: "http://127.0.0.1:8080"))
    #expect(first.name == "terrace.example.com")
    profiles.save(first)
    profiles.save(second)
    profiles.move(second.id, by: -1)
    profiles.move(second.id, by: -1)
    #expect(profiles.items == [second, first])
    #expect(profiles.active == first)
    profiles.select(second.id)
    let edit = try #require(Profile(id: second.id, name: "Edited", address: second.url.absoluteString))
    profiles.save(edit)
    profiles.persist(in: defaults)
    var saved = Profiles(defaults: defaults)
    #expect(saved.active == edit)
    saved.remove(second.id)
    #expect(saved.active == first)
    saved.remove(first.id)
    #expect(saved.active == nil)
    let env = ["TERRACE_DESKTOP_URL": first.url.absoluteString]
    #expect(Profile.overrideAddress(arguments: [], environment: env) == first.url.absoluteString)
    #expect(Profile.overrideAddress(arguments: ["--url", second.url.absoluteString], environment: env) == second.url.absoluteString)
    #expect(Profile.overrideAddress(arguments: ["--url"], environment: env) == "")
}

@Test(arguments: ["", "https://", "file:///tmp", "ftp://example.com", "http://example.com:65536",
                  "https://example.com:0", "https://name@example.com", "http://bad host"])
func invalidAddresses(_ text: String) {
    #expect(Profile(address: text) == nil)
}

@Test func navigation() {
    let idp = URL(string: "https://login.example.com/auth")!
    let same = URL(string: "https://TERRACE.example.com:443/callback")!
    #expect(Route.classify(server: server, url: idp, clicked: false, popup: false) == .webView)
    #expect(Route.classify(server: server, url: idp, clicked: true, popup: false) == .browser)
    #expect(Route.classify(server: server, url: idp, clicked: false, popup: true) == .browser)
    #expect(Route.classify(server: server, url: same, clicked: true, popup: false) == .webView)
    #expect(Route.classify(server: server, url: same, clicked: true, popup: true) == .newWindow)
    #expect(Route.classify(server: server, url: same, clicked: true, popup: false, download: true) == .download)
    for suffix in ["file?download=1", "library/item/download", "api/threads/t/export"] {
        let target = URL(string: suffix, relativeTo: server)!.absoluteURL
        #expect(Route.classify(server: server, url: target, clicked: true, popup: true) == .download)
    }
    let blob = URL(string: "blob:https://terrace.example.com/item")!
    #expect(Route.classify(server: server, url: blob, clicked: false, popup: false) == .webView)
    #expect(Route.classify(server: server, url: blob, clicked: true, popup: false, download: true) == .download)
    let inline = URL(string: "download?inline=1", relativeTo: server)!.absoluteURL
    #expect(Route.classify(server: server, url: inline, clicked: true, popup: true) == .newWindow)
    #expect(Route.classify(server: server, url: URL(fileURLWithPath: "/"), clicked: true, popup: true) == .cancel)
    #expect(Origin(server)?.matches(scheme: "https", host: "terrace.example.com", port: 0) == true)
    #expect(Origin(server)?.matches(scheme: "https", host: "terrace.example.com", port: 8443) == false)
}

@Test func multiHopSignIn() {
    let terrace = URL(string: "https://TERRACE.example.com:443/project")!
    let gateway = URL(string: "https://login.example.com/sign-in")!
    let provider = URL(string: "https://auth.example.com/authorize")!

    func click(from current: URL, to url: URL, popup: Bool = false) -> Route {
        Route.classify(server: server, current: current, url: url, clicked: true, popup: popup)
    }

    #expect(Route.classify(server: server, current: terrace, url: gateway, clicked: false, popup: false) == .webView)
    #expect(click(from: gateway, to: provider) == .webView)
    #expect(click(from: provider, to: terrace) == .webView)
    #expect(click(from: terrace, to: provider) == .browser)
    #expect(click(from: gateway, to: provider, popup: true) == .browser)
    #expect(click(from: URL(string: "about:blank")!, to: provider) == .browser)
    for address in ["javascript:void(0)", "file:///tmp", "data:text/plain,test", "about:config"] {
        #expect(click(from: gateway, to: URL(string: address)!) == .cancel)
    }
}

@Test(arguments: ["about:blank", "about:srcdoc"])
func embeddedDocuments(_ address: String) {
    let url = URL(string: address)!
    #expect(Route.classify(server: server, url: url, clicked: false, popup: false) == .webView)
    #expect(Route.classify(server: server, url: url, clicked: false, popup: true) == .newWindow)
}

@Test func messagesAndCounts() {
    let counts = Counts(unread: 5, attention: 2)
    #expect(DesktopMessage(["type": "badge", "attention": 2, "unread": 5], server: server) == .badge(counts))
    for invalid in [-1, true, 1.5, "2"] as [Any] {
        #expect(DesktopMessage(["type": "badge", "attention": invalid, "unread": 1], server: server) == nil)
    }
    let id = server
    let windows = [(id, counts), (id, counts), (URL(string: "http://127.0.0.1:8080")!, Counts(unread: 4))]
    #expect(Counts.total(windows, useUnread: true) == 9)
    #expect(Counts.total(windows, useUnread: false) == 2)
    #expect(Counts.total([], useUnread: false) == 0)
    let target = "?project=p#thread/t"
    let note = ["type": "notify", "title": "Input", "body": "Example", "url": target, "tag": "a"]
    #expect(DesktopMessage(note, server: server) == .notify(title: "Input", body: "Example",
        url: URL(string: target, relativeTo: server)!.absoluteURL, tag: "a"))
    for url in ["//other.example.com", "javascript:void(0)", "http://terrace.example.com"] {
        #expect(DesktopMessage(["type": "notify", "title": "Input", "url": url], server: server) == nil)
    }
}

@Test func downloadPathsAndAgentState() {
    let folder = URL(fileURLWithPath: "/tmp", isDirectory: true)
    let result = DownloadName.destination(in: folder, suggested: "../file.txt") {
        ["file.txt", "file 2.txt"].contains($0.lastPathComponent)
    }
    #expect(result == folder.appendingPathComponent("file 3.txt"))
    #expect(DownloadName.destination(in: folder, suggested: "..") { _ in false }.lastPathComponent == "Download")
    #expect(BridgeStatus(output: "\tstate = running\n", exitCode: 0) == .running)
    #expect(BridgeStatus(output: "state = not running", exitCode: 0) == .stopped)
    #expect(BridgeStatus(output: "state = running", exitCode: 1) == .unavailable)
}
