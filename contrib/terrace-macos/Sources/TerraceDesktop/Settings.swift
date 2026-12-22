import AppKit
import WebKit
import TerraceDesktopCore

@MainActor
final class Settings: NSObject {
    private unowned let app: App
    private let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 490, height: 320),
                                  styleMask: [.titled, .closable], backing: .buffered, defer: false)
    private let picker = NSPopUpButton()
    private let address = NSTextField(labelWithString: "")
    private let status = NSButton(checkboxWithTitle: "Show Terrace in the menu bar", target: nil, action: nil)
    private let notifications = NSButton(checkboxWithTitle: "Allow native notifications", target: nil, action: nil)
    private let badge = NSButton(checkboxWithTitle: "Count unread messages instead of requests for input",
                                 target: nil, action: nil)
    private var actions: [NSButton] = []

    init(app: App) {
        self.app = app
        super.init()
        window.title = "Terrace Settings"
        window.isReleasedWhenClosed = false
        window.center()
        picker.autoenablesItems = false
        picker.target = self
        picker.action = #selector(selectProfile)
        address.textColor = .secondaryLabelColor
        address.lineBreakMode = .byTruncatingMiddle
        address.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        func button(_ title: String, _ action: Selector) -> NSButton {
            NSButton(title: title, target: self, action: action)
        }
        actions = [button("Edit…", #selector(edit)), button("Remove", #selector(remove)),
                   button("↑", #selector(up)), button("↓", #selector(down)),
                   button("Set Default", #selector(setDefault))]
        let row = NSStackView(views: [button("Add…", #selector(add))] + actions)
        row.spacing = 5
        for toggle in [status, notifications, badge] {
            toggle.target = self
            toggle.action = #selector(change(_:))
        }
        let content = NSStackView(views: [NSTextField(labelWithString: "Servers"), picker, address, row,
                                          NSBox.separator(), status, notifications, badge,
                                          button("Clear Website Data…", #selector(clearData))])
        content.orientation = .vertical
        content.alignment = .leading
        content.spacing = 10
        content.translatesAutoresizingMaskIntoConstraints = false
        let parent = window.contentView!
        parent.addSubview(content)
        NSLayoutConstraint.activate([
            content.leadingAnchor.constraint(equalTo: parent.leadingAnchor, constant: 24),
            content.trailingAnchor.constraint(equalTo: parent.trailingAnchor, constant: -24),
            content.centerYAnchor.constraint(equalTo: parent.centerYAnchor),
            picker.widthAnchor.constraint(equalTo: content.widthAnchor),
            address.widthAnchor.constraint(equalTo: content.widthAnchor)
        ])
    }

    func show(onboarding: Bool = false) {
        NSApp.activate()
        refresh(app.profiles.activeID)
        status.state = app.showStatus ? .on : .off
        notifications.state = app.notifications ? .on : .off
        badge.state = app.useUnread ? .on : .off
        window.makeKeyAndOrderFront(nil)
        if onboarding && window.attachedSheet == nil { editor(nil, onboarding: true) }
    }

    private var selected: Profile? {
        let i = picker.indexOfSelectedItem
        return app.profiles.items.indices.contains(i) ? app.profiles.items[i] : nil
    }

    private func refresh(_ id: UUID?) {
        picker.removeAllItems()
        for item in app.profiles.items {
            let suffix = item.id == app.profiles.activeID ? "  ·  Default" : ""
            picker.menu?.addItem(withTitle: item.name + suffix, action: nil, keyEquivalent: "")
        }
        if !app.profiles.items.isEmpty {
            picker.selectItem(at: app.profiles.items.firstIndex { $0.id == id } ?? 0)
        }
        selectProfile()
    }

    @objc private func selectProfile() {
        address.stringValue = selected?.url.absoluteString ?? "Add a server to get started."
        picker.isEnabled = selected != nil
        for button in actions { button.isEnabled = selected != nil }
        actions[2].isEnabled = picker.indexOfSelectedItem > 0
        actions[3].isEnabled = selected != nil && picker.indexOfSelectedItem < app.profiles.items.count - 1
        actions[4].isEnabled = selected?.id != app.profiles.activeID
    }

    @objc private func add() { editor(nil) }
    @objc private func edit() { editor(selected) }

    private func editor(_ existing: Profile?, onboarding: Bool = false, draft: (String, String)? = nil) {
        let alert = NSAlert()
        alert.messageText = onboarding ? "Welcome to Terrace" : (existing == nil ? "Add Server" : "Edit Server")
        alert.informativeText = draft == nil ? "Connect to a trusted Terrace server."
            : "Enter a valid HTTP or HTTPS server URL without credentials."
        alert.addButton(withTitle: onboarding ? "Connect" : "Save")
        alert.addButton(withTitle: "Cancel")
        let url = NSTextField(string: draft?.0 ?? existing?.url.absoluteString ?? "")
        url.placeholderString = "https://terrace.example.com"
        let name = NSTextField(string: draft?.1 ?? existing?.name ?? "")
        name.placeholderString = "Optional"
        let grid = NSGridView(views: [[NSTextField(labelWithString: "Server URL"), url],
                                     [NSTextField(labelWithString: "Name"), name]])
        grid.frame = NSRect(x: 0, y: 0, width: 370, height: 62)
        grid.column(at: 1).width = 276
        alert.accessoryView = grid
        alert.window.initialFirstResponder = url
        url.nextKeyView = name
        alert.beginSheetModal(for: window) { [self] response in
            guard response == .alertFirstButtonReturn else { return }
            guard let profile = Profile(id: existing?.id ?? UUID(), name: name.stringValue,
                                        address: url.stringValue) else {
                editor(existing, onboarding: onboarding, draft: (url.stringValue, name.stringValue))
                return
            }
            app.profiles.save(profile)
            app.profilesChanged()
            refresh(profile.id)
            if onboarding || app.browsers.isEmpty {
                window.close()
                app.open(profile)
            }
        }
    }

    @objc private func remove() {
        guard let selected else { return }
        let alert = NSAlert()
        alert.messageText = "Remove \(selected.name)?"
        alert.informativeText = "Its windows will close. Website data will remain on this Mac."
        alert.addButton(withTitle: "Remove")
        alert.addButton(withTitle: "Cancel")
        alert.beginSheetModal(for: window) { [self] response in
            guard response == .alertFirstButtonReturn else { return }
            app.profiles.remove(selected.id)
            app.profilesChanged()
            refresh(app.profiles.activeID)
        }
    }

    @objc private func up() { move(-1) }
    @objc private func down() { move(1) }
    private func move(_ offset: Int) {
        guard let selected else { return }
        app.profiles.move(selected.id, by: offset)
        app.profilesChanged()
        refresh(selected.id)
    }

    @objc private func setDefault() {
        guard let selected else { return }
        app.profiles.select(selected.id)
        app.profilesChanged()
        refresh(selected.id)
    }

    @objc private func change(_ sender: NSButton) {
        let enabled = sender.state == .on
        if sender === status {
            app.showStatus = enabled
            app.updateStatus()
        } else if sender === badge {
            app.useUnread = enabled
            app.updateBadge()
        } else {
            app.notifications = enabled
            Task { await app.refreshPermission(request: enabled) }
        }
    }

    @objc private func clearData() {
        let alert = NSAlert()
        alert.messageText = "Clear website data for all servers?"
        alert.informativeText = "This removes cookies, caches and local website storage, signs you out and reloads all windows."
        alert.addButton(withTitle: "Clear Data")
        alert.addButton(withTitle: "Cancel")
        alert.beginSheetModal(for: window) { [self] response in
            guard response == .alertFirstButtonReturn else { return }
            WKWebsiteDataStore.default().removeData(ofTypes: WKWebsiteDataStore.allWebsiteDataTypes(),
                                                    modifiedSince: .distantPast) { [self] in
                for browser in app.browsers { browser.replace(with: browser.profile) }
            }
        }
    }
}

private extension NSBox {
    static func separator() -> NSBox {
        let box = NSBox()
        box.boxType = .separator
        return box
    }
}
