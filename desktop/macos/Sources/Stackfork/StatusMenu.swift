import AppKit
import ServiceManagement

enum LoginItemState: Equatable {
    case on, off, requiresApproval
    /// The bundle is not in /Applications or ~/Applications.
    case wrongLocation
}

/// Open at Login is the system's state only (D11): the app stores nothing.
@MainActor
enum LoginItem {
    static func state() -> LoginItemState {
        guard InstallLocation.allowsLoginItem(bundlePath: Bundle.main.bundlePath, home: NSHomeDirectory()) else {
            return .wrongLocation
        }
        switch SMAppService.mainApp.status {
        case .enabled: return .on
        case .requiresApproval: return .requiresApproval
        default: return .off
        }
    }

    static func toggle() throws {
        let service = SMAppService.mainApp
        if service.status == .enabled || service.status == .requiresApproval {
            try service.unregister()
        } else {
            try service.register()
        }
    }

    static func openSettings() { SMAppService.openSystemSettingsLoginItems() }
}

/// The icon in the menu bar. A press on it opens the panel.
@MainActor
final class StatusMenu: NSObject, NSWindowDelegate {
    struct Handlers {
        var opened: () -> Void
        var closed: () -> Void
        var perform: (MenuCommand) -> Void
        var loginState: () -> LoginItemState
    }

    var model: MenuModel { didSet { show() } }
    private(set) var isOpen = false

    private let handlers: Handlers
    private let statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
    private let dot = Dot(frame: .zero)
    private lazy var panel = MenuPanel(model: model) { [weak self] in self?.act($0) }
    private var clicks: Any?

    init(model: MenuModel, handlers: Handlers) {
        self.model = model
        self.handlers = handlers
        super.init()
        NSWorkspace.shared.notificationCenter.addObserver(self, selector: #selector(changedSpace), name: NSWorkspace.activeSpaceDidChangeNotification, object: nil)
        guard let button = statusItem.button else { return }
        button.image = StackGlyph.image()
        button.target = self
        button.action = #selector(toggle)
        dot.translatesAutoresizingMaskIntoConstraints = false
        button.addSubview(dot)
        NSLayoutConstraint.activate([
            dot.widthAnchor.constraint(equalToConstant: 6), dot.heightAnchor.constraint(equalToConstant: 6),
            dot.centerXAnchor.constraint(equalTo: button.centerXAnchor, constant: 8), dot.centerYAnchor.constraint(equalTo: button.centerYAnchor, constant: -7),
        ])
        // The press opens the panel, like a menu. The button does not get it: at
        // the release it would take its highlight back. Its own action is for
        // VoiceOver, and for a system that does not send the press here.
        _ = NSEvent.addLocalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] event in
            let isTaken = MainActor.assumeIsolated {
                guard let self, let window = self.statusItem.button?.window, event.window === window, !event.modifierFlags.contains(.command) else { return false }
                self.toggle()
                return true
            }
            return isTaken ? nil : event
        }
        show()
    }

    private func show() {
        dot.isHidden = !model.needsYou
        statusItem.button?.setAccessibilityLabel(model.needsYou ? "Stackfork, \(model.notice?.title ?? "")" : "Stackfork")
        if isOpen { panel.model = model }
    }

    // MARK: Open and close

    @objc private func toggle() { isOpen ? close() : open() }

    private func open() {
        isOpen = true
        handlers.opened()
        panel.model = model
        panel.delegate = self
        panel.place(under: icon, in: (statusItem.button?.window?.screen ?? NSScreen.main)?.visibleFrame ?? .zero)
        panel.makeKeyAndOrderFront(nil)
        statusItem.button?.highlight(true)
        clicks = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown, .otherMouseDown]) { [weak self] _ in
            MainActor.assumeIsolated { self?.leave() }
        }
    }

    private func close() {
        guard isOpen else { return }
        isOpen = false
        if let clicks { NSEvent.removeMonitor(clicks) }
        clicks = nil
        panel.orderOut(nil)
        statusItem.button?.highlight(false)
        handlers.closed()
    }

    /// The person went elsewhere. A press on the icon is not elsewhere: it closes
    /// the panel by itself, and after this it would open it again.
    private func leave() {
        if NSEvent.pressedMouseButtons != 0, icon.contains(NSEvent.mouseLocation) { return }
        close()
    }

    func windowDidResignKey(_ notification: Notification) { leave() }

    @objc private func changedSpace() { close() }

    /// Where the icon is on the screen. The pointer that pressed it is there too.
    private var icon: NSRect {
        guard let button = statusItem.button, let window = button.window else { return NSRect(origin: NSEvent.mouseLocation, size: .zero) }
        return window.convertToScreen(button.convert(button.bounds, to: nil))
    }

    // MARK: Commands

    private func act(_ command: MenuCommand) {
        switch command {
        case .settings: showSettings()
        case .more(let project): showActions(of: project)
        case .close: close()
        case .run, .fold, .restartDashboard, .toggleLogin: handlers.perform(command) // the panel shows what happens
        default:
            close()
            handlers.perform(command)
        }
    }

    /// The settings and the actions without a button are in menus of the system.
    private func showSettings() {
        let menu = CommandMenu { [weak self] in self?.act($0) }
        switch handlers.loginState() {
        case .on: menu.add("Open at Login", .toggleLogin, isOn: true)
        case .off: menu.add("Open at Login", .toggleLogin)
        case .requiresApproval:
            menu.add("Open at Login", .toggleLogin, isOn: true)
            menu.add("Approve in System Settings…", .approveLogin)
        case .wrongLocation: menu.add("Move Stackfork to Applications to open it at login", nil)
        }
        menu.addItem(.separator())
        menu.add("Show Dashboard Log…", .showLog)
        panel.popUp(menu, under: .settings)
    }

    private func showActions(of project: String) {
        let menu = CommandMenu { [weak self] in self?.act($0) }
        for action in model.actions(of: project) { menu.add(action.title, action.enabled ? action.command : nil) }
        menu.addItem(.separator())
        menu.add("Show in the dashboard", .show(project: project))
        panel.popUp(menu, under: .more(project: project))
    }
}

/// A menu of the system whose items are commands. An item without one is dimmed.
final class CommandMenu: NSMenu {
    private let act: (MenuCommand) -> Void

    init(act: @escaping (MenuCommand) -> Void) {
        self.act = act
        super.init(title: "")
        autoenablesItems = false
    }

    required init(coder: NSCoder) { fatalError("made in code") }

    func add(_ title: String, _ command: MenuCommand?, isOn: Bool = false) {
        let item = NSMenuItem(title: title, action: #selector(choose), keyEquivalent: "")
        item.target = self
        item.representedObject = command
        item.isEnabled = command != nil
        item.state = isOn ? .on : .off
        addItem(item)
    }

    @objc private func choose(_ item: NSMenuItem) {
        if let command = item.representedObject as? MenuCommand { act(command) }
    }
}

/// The mark on the icon that says that the dashboard gave up.
private final class Dot: NSView {
    override func draw(_ dirtyRect: NSRect) {
        Swatch.dotAttention.nsColor.setFill()
        NSBezierPath(ovalIn: bounds).fill()
    }
}
