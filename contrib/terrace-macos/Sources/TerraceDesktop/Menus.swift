import AppKit
import TerraceDesktopCore

extension App: NSMenuDelegate {
    func installMenus() {
        let bar = NSMenu()
        NSApp.mainMenu = bar
        func menu(_ title: String) -> NSMenu {
            let menu = NSMenu(title: title)
            bar.addItem(withTitle: title, action: nil, keyEquivalent: "").submenu = menu
            return menu
        }
        let main = menu("Terrace")
        main.add("About Terrace", #selector(NSApplication.orderFrontStandardAboutPanel(_:)))
        main.addItem(.separator())
        main.add("Settings…", #selector(preferences), ",", self)
        main.addItem(.separator())
        main.add("Hide Terrace", #selector(NSApplication.hide(_:)), "h")
        main.add("Hide Others", #selector(NSApplication.hideOtherApplications(_:)), "h", modifiers: [.command, .option])
        main.add("Show All", #selector(NSApplication.unhideAllApplications(_:)))
        main.addItem(.separator())
        main.add("Quit Terrace", #selector(NSApplication.terminate(_:)), "q")
        let file = menu("File")
        file.add("New Window", #selector(newWindow), "n", self)
        file.add("Close Window", #selector(NSWindow.performClose(_:)), "w")
        let edit = menu("Edit")
        edit.add("Undo", Selector(("undo:")), "z")
        edit.add("Redo", Selector(("redo:")), "Z")
        edit.addItem(.separator())
        edit.add("Cut", #selector(NSText.cut(_:)), "x")
        edit.add("Copy", #selector(NSText.copy(_:)), "c")
        edit.add("Paste", #selector(NSText.paste(_:)), "v")
        edit.add("Delete", #selector(NSText.delete(_:)))
        edit.add("Select All", #selector(NSText.selectAll(_:)), "a")
        let view = menu("View")
        view.add("Back", #selector(back), "[", self)
        view.add("Forward", #selector(forward), "]", self)
        view.add("Reload", #selector(reload), "r", self)
        view.addItem(.separator())
        view.add("Zoom In", #selector(zoomIn), "+", self)
        view.add("Zoom In", #selector(zoomIn), "=", self)
        view.items.last?.isHidden = true
        view.items.last?.allowsKeyEquivalentWhenHidden = true
        view.add("Zoom Out", #selector(zoomOut), "-", self)
        view.add("Actual Size", #selector(resetZoom), "0", self)
        view.addItem(.separator())
        view.add("Enter Full Screen", #selector(NSWindow.toggleFullScreen(_:)), "f", modifiers: [.command, .control])
        bar.addItem(withTitle: "Server", action: nil, keyEquivalent: "").submenu = servers
        let window = menu("Window")
        window.add("Minimize", #selector(NSWindow.performMiniaturize(_:)), "m")
        window.add("Zoom", #selector(NSWindow.performZoom(_:)))
        window.add("Bring All to Front", #selector(NSApplication.arrangeInFront(_:)))
        NSApp.windowsMenu = window
        refreshMenus()
    }

    @objc func back() { current?.web.goBack() }
    @objc func forward() { current?.web.goForward() }
    @objc func reload() { current?.reload() }
    @objc func zoomIn() { if let web = current?.web { web.pageZoom = min(3, web.pageZoom + 0.1) } }
    @objc func zoomOut() { if let web = current?.web { web.pageZoom = max(0.5, web.pageZoom - 0.1) } }
    @objc func resetZoom() { current?.web.pageZoom = 1 }

    func populateServers(_ menu: NSMenu, shortcuts: Bool) {
        menu.removeAllItems()
        for (index, profile) in profiles.items.enumerated() {
            let key = shortcuts && index < 9 ? String(index + 1) : ""
            let item = menu.addItem(withTitle: profile.name, action: #selector(switchServer(_:)), keyEquivalent: key)
            item.tag = index
            item.target = self
            item.state = current?.profile.id == profile.id ? .on : .off
        }
        if !menu.items.isEmpty { menu.addItem(.separator()) }
        menu.add("Manage Servers…", #selector(preferences), "", self)
    }

    func updateStatus() {
        if let status {
            NSStatusBar.system.removeStatusItem(status)
            self.status = nil
        }
        guard showStatus else { return }
        let item = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        item.button?.image = NSImage(systemSymbolName: "square.stack.3d.up", accessibilityDescription: "Terrace")
        item.button?.imagePosition = .imageLeading
        item.menu = NSMenu()
        item.menu?.delegate = self
        status = item
        updateBadge()
        checkBridge()
    }

    func menuNeedsUpdate(_ menu: NSMenu) {
        menu.removeAllItems()
        menu.add("Show Terrace", #selector(show), "", self)
        menu.add("New Window", #selector(newWindow), "n", self)
        let picker = NSMenu()
        populateServers(picker, shortcuts: false)
        menu.addItem(withTitle: "Server", action: nil, keyEquivalent: "").submenu = picker
        if let bridgeStatus {
            menu.addItem(withTitle: "Agent Bridge · \(bridgeStatus.rawValue)", action: nil, keyEquivalent: "")
        }
        menu.addItem(.separator())
        menu.add("Settings…", #selector(preferences), ",", self)
        menu.add("Quit Terrace", #selector(NSApplication.terminate(_:)), "q", NSApp)
        checkBridge()
    }

    private func checkBridge() {
        Task {
            bridgeStatus = await Task.detached(priority: .utility) { () -> BridgeStatus? in
                let label = "org.terrace.bridge"
                let plist = FileManager.default.homeDirectoryForCurrentUser
                    .appendingPathComponent("Library/LaunchAgents/\(label).plist")
                guard FileManager.default.fileExists(atPath: plist.path) else { return nil }
                let process = Process()
                process.executableURL = URL(fileURLWithPath: "/bin/launchctl")
                process.arguments = ["print", "gui/\(getuid())/\(label)"]
                let pipe = Pipe()
                process.standardOutput = pipe
                process.standardError = FileHandle.nullDevice
                do { try process.run() } catch { return .unavailable }
                let data = pipe.fileHandleForReading.readDataToEndOfFile()
                process.waitUntilExit()
                return BridgeStatus(output: String(decoding: data, as: UTF8.self), exitCode: process.terminationStatus)
            }.value
        }
    }
}

private extension NSMenu {
    func add(_ title: String, _ action: Selector, _ key: String = "", _ target: AnyObject? = nil,
             modifiers: NSEvent.ModifierFlags = .command) {
        let item = addItem(withTitle: title, action: action, keyEquivalent: key)
        item.keyEquivalentModifierMask = modifiers
        item.target = target
    }
}
