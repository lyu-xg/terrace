import AppKit
import WebKit
import UserNotifications
import TerraceDesktopCore

@main
@MainActor
final class App: NSObject, NSApplicationDelegate {
    static func main() {
        guard Bundle.main.bundleIdentifier != nil else {
            print("Run ./build-app.sh and open build/Terrace.app to use native notifications.")
            return
        }
        let application = NSApplication.shared
        let delegate = App()
        application.setActivationPolicy(.regular)
        application.delegate = delegate
        withExtendedLifetime(delegate) { application.run() }
    }

    var profiles = Profiles()
    var browsers: [Browser] = []
    var current: Browser? {
        browsers.first { $0.window.isMainWindow } ?? browsers.last
    }
    var override: Profile?
    var defaultProfile: Profile? { override ?? profiles.active }
    lazy var settings = Settings(app: self)
    let servers = NSMenu(title: "Server")
    var status: NSStatusItem?
    var bridgeStatus: BridgeStatus?
    let downloads = Downloads()
    let center = UNUserNotificationCenter.current()
    var permission = "default"
    var notifications: Bool {
        get { UserDefaults.standard.bool(forKey: "notifications") }
        set { UserDefaults.standard.set(newValue, forKey: "notifications") }
    }
    var showStatus: Bool {
        get { UserDefaults.standard.bool(forKey: "showStatus") }
        set { UserDefaults.standard.set(newValue, forKey: "showStatus") }
    }
    var useUnread: Bool {
        get { UserDefaults.standard.bool(forKey: "useUnread") }
        set { UserDefaults.standard.set(newValue, forKey: "useUnread") }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        UserDefaults.standard.register(defaults: ["notifications": true, "showStatus": true])
        configureNotifications()
        installMenus()
        updateStatus()
        if let text = Profile.overrideAddress(arguments: CommandLine.arguments,
                                              environment: ProcessInfo.processInfo.environment) {
            override = Profile(address: text)
            if override == nil {
                let alert = NSAlert()
                alert.messageText = "Invalid launch URL"
                alert.informativeText = "Provide an HTTP or HTTPS server URL without credentials."
                alert.runModal()
                settings.show()
                return
            }
        }
        NSApp.activate()
        Task {
            await refreshPermission()
            if browsers.isEmpty { newWindow() }
        }
    }

    func applicationDidBecomeActive(_ notification: Notification) {
        Task { await refreshPermission() }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        show()
        return false
    }

    @objc func show() {
        NSApp.activate()
        if let current { current.window.makeKeyAndOrderFront(nil) }
        else { newWindow() }
    }

    @objc func newWindow() {
        guard let profile = defaultProfile else {
            settings.show(onboarding: true)
            return
        }
        open(profile)
    }

    @discardableResult
    func open(_ profile: Profile, url: URL? = nil, configuration: WKWebViewConfiguration? = nil) -> Browser {
        let browser = Browser(app: self, profile: profile, configuration: configuration)
        browsers.append(browser)
        browser.window.makeKeyAndOrderFront(nil)
        if configuration == nil { browser.load(url ?? profile.url) }
        refreshMenus()
        return browser
    }

    @objc func preferences() { settings.show() }
    @objc func switchServer(_ item: NSMenuItem) {
        guard profiles.items.indices.contains(item.tag) else { return }
        switchTo(profiles.items[item.tag])
    }

    func switchTo(_ profile: Profile) {
        NSApp.activate()
        if let current {
            if current.profile != profile { current.replace(with: profile) }
            current.window.makeKeyAndOrderFront(nil)
        } else {
            open(profile)
        }
        refreshMenus()
    }

    func profilesChanged() {
        profiles.persist()
        for browser in browsers where browser.profile != override {
            if let saved = profiles.items.first(where: { $0.id == browser.profile.id }) {
                if saved.url != browser.profile.url {
                    browser.replace(with: saved)
                } else if saved.name != browser.profile.name {
                    browser.profile = saved
                    browser.window.title = "Terrace — \(saved.name)"
                }
            } else {
                browser.window.close()
            }
        }
        refreshMenus()
    }

    func refreshMenus() {
        populateServers(servers, shortcuts: true)
        for browser in browsers { browser.refreshPicker() }
        updateBadge()
    }

    func updateBadge() {
        let count = Counts.total(browsers.map { ($0.profile.url, $0.counts) }, useUnread: useUnread)
        NSApp.dockTile.badgeLabel = count == 0 ? nil : String(count)
        status?.button?.title = count == 0 ? "" : " \(count)"
    }
}
