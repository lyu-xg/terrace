import AppKit
import UserNotifications
import WebKit
import TerraceDesktopCore

extension App: UNUserNotificationCenterDelegate {
    func configureNotifications() {
        center.delegate = self
        let reveal = UNNotificationAction(identifier: "reveal", title: "Reveal in Finder", options: [.foreground])
        center.setNotificationCategories([
            UNNotificationCategory(identifier: "download", actions: [reveal], intentIdentifiers: [])
        ])
    }

    func refreshPermission(request: Bool = false) async {
        if request && notifications {
            _ = try? await center.requestAuthorization(options: [.alert, .sound, .badge])
        }
        let authorization = await center.notificationSettings().authorizationStatus
        let value: String
        switch authorization {
        case .authorized, .provisional, .ephemeral: value = "granted"
        case .notDetermined: value = "default"
        default: value = "denied"
        }
        permission = notifications ? value : "denied"
        for browser in browsers { browser.updateScripts() }
    }

    func notify(browser: Browser, title: String, body: String, url: URL, tag: String) {
        guard notifications, permission == "granted" else { return }
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        content.sound = .default
        let profileID = browser.profile.id.uuidString
        content.userInfo = ["server": profileID, "browser": browser.id.uuidString,
                            "url": url.absoluteString, "tag": tag]
        let identifier = profileID + "/" + (tag.isEmpty ? UUID().uuidString : tag)
        center.add(UNNotificationRequest(identifier: identifier, content: content, trigger: nil))
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
                                            willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        [.banner, .sound]
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter,
                                            didReceive response: UNNotificationResponse) async {
        guard response.actionIdentifier == UNNotificationDefaultActionIdentifier ||
              response.actionIdentifier == "reveal" else { return }
        let info = response.notification.request.content.userInfo as? [String: String] ?? [:]
        await activateNotification(info)
    }

    private func activateNotification(_ info: [String: String]) {
        if let file = info["download"] {
            NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: file)])
            return
        }
        NSApp.activate()
        let all = profiles.items + [override].compactMap { $0 }
        guard let profile = all.first(where: { $0.id.uuidString == info["server"] }),
              let text = info["url"], let url = URL(string: text), Origin(url) == Origin(profile.url) else {
            show()
            return
        }
        let matching = browsers.filter { $0.profile.id == profile.id }
        guard let browser = matching.first(where: { $0.id.uuidString == info["browser"] }) ?? matching.last else {
            open(profile, url: url)
            return
        }
        browser.window.makeKeyAndOrderFront(nil)
        // Let the original page preserve in-progress forms. If the document
        // was replaced, use the target captured when the request arrived.
        let web = browser.web!
        guard Origin(web.url ?? profile.url) == Origin(profile.url) else {
            browser.load(url)
            return
        }
        web.callAsyncJavaScript("return window.__terraceClick?.(tag) === true",
                                arguments: ["tag": info["tag"] ?? ""], in: nil, in: .page) { result in
            guard browser.web === web, browser.profile == profile else { return }
            if case .success(let handled) = result, handled as? Bool == true { return }
            browser.load(url)
        }
    }
}
