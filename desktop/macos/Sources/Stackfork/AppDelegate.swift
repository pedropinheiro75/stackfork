import AppKit

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    private let scheduler = DispatchScheduler()
    private let window = DashboardWindow()
    private var statusMenu: StatusMenu?
    private var poller: MenuPoller?
    private var supervisor: Supervisor?
    private lazy var menu = MenuStore { [unowned self] in statusMenu?.model = MenuModel($0) }
    private let presenter: any AlertPresenting = PanelAlertPresenter()
    private var quit: QuitCoordinator?
    private var logWindow: NSWindow?
    /// The first ready opens the window, unless macOS started the app at login.
    private var showOnReady = true
    private var shortcut: DashboardShortcut?
    /// Log lines from before the supervisor exists.
    private var earlyLog: [String] = []

    func applicationDidFinishLaunching(_ notification: Notification) {
        // ponytail: the legacy login-item flag; SMAppService launches may not set it, so the window can open at login too.
        let event = NSAppleEventManager.shared().currentAppleEvent
        if event?.paramDescriptor(forKeyword: keyAEPropData)?.enumCodeValue == keyAELaunchedAsLogInItem {
            showOnReady = false
        }
        buildMainMenu()
        shortcut = DashboardShortcut(registrar: GlobalHotKey(), show: { [unowned self] in window.show() },
                                     log: { earlyLog.append($0) })
        if let resources = Bundle.main.resourceURL { Typeface.register(in: resources.appendingPathComponent("Fonts")) }
        if shortcut?.active == true { menu.state.shortcut = GlobalHotKey.label }
        poller = MenuPoller(scheduler: scheduler) { [weak self] in Task { await self?.menu.refresh() } }
        statusMenu = StatusMenu(model: MenuModel(menu.state), handlers: .init(
            opened: { [unowned self] in
                menu.isOpen = true
                poller?.menuOpened()
            },
            closed: { [unowned self] in
                menu.isOpen = false
                poller?.menuClosed()
            },
            perform: { [unowned self] in perform($0) },
            loginState: { LoginItem.state() }))

        // The login shell read can take up to 5 s: off the main thread.
        Task { [weak self] in
            let result = await Task.detached { ChildEnvironment.resolve() }.value
            self?.startSupervisor(result)
        }
    }

    /// Opening the app again (Finder, Dock, Spotlight) shows the dashboard.
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        window.show()
        return false
    }

    private func startSupervisor(_ environment: ChildEnvironment.Result) {
        // Always the helper inside this bundle, never a stackfork found on PATH (D3).
        let helper = Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/stackfork")
        guard FileManager.default.isExecutableFile(atPath: helper.path) else {
            menu.state.incomplete = true
            return
        }
        menu.state.usedDefaultPath = environment.usedDefaultPath
        let launcher = ProcessLauncher(executable: helper, arguments: ["dashboard", "--supervised"],
                                       environment: environment.environment)
        let supervisor = Supervisor(launcher: launcher, scheduler: scheduler)
        supervisor.onChange = { [weak self, unowned supervisor] in self?.menu.state.dashboard = supervisor.state }
        supervisor.onReady = { [weak self] ready in self?.dashboardReady(ready) }
        earlyLog.forEach { supervisor.note($0) }
        earlyLog = []
        self.supervisor = supervisor
        supervisor.start()
    }

    private func dashboardReady(_ ready: ReadyLine) {
        guard let endpoint = DashboardEndpoint(ready), let url = URL(string: ready.url) else { return }
        menu.connect(APIClient(endpoint: endpoint)) // the token lives here, in memory only
        window.load(url)
        if showOnReady {
            showOnReady = false
            window.show()
        }
        Task { await menu.refresh() }
    }

    // MARK: The menu

    private func perform(_ command: MenuCommand) {
        switch command {
        case .openDashboard: window.show()
        case .startBranch: show(at: "start-a-branch")
        case .show(let project): show(at: "environment/\(project)")
        case .run(let action, let project): Task { if let outcome = await menu.run(action, project: project) { report(outcome) } }
        case .visit(let url): NSWorkspace.shared.open(url)
        case .fold(let repo): menu.state.unfolded.formSymmetricDifference([repo])
        case .restartDashboard: supervisor?.start()
        case .showLog: showLog()
        case .openDocker(let app): NSWorkspace.shared.openApplication(at: app, configuration: .init())
        case .toggleLogin: toggleLogin()
        case .approveLogin: LoginItem.openSettings()
        case .quit: NSApp.terminate(nil)
        case .settings, .more, .close: break // the menu does these by itself
        }
    }

    private func show(at place: String) {
        window.go(to: place)
        window.show()
    }

    private func report(_ outcome: ActionOutcome) {
        switch outcome {
        case .done, .tokenChanged:
            break // a changed token means a new ready line is coming
        case .alreadyRunning:
            alert("An action is already running for this branch.", offerDashboard: false)
        case .refused(let message):
            alert("The dashboard refused the request: \(message)", offerDashboard: true)
        case .failed(let message), .transport(let message):
            alert(message, offerDashboard: true)
        }
    }

    private func alert(_ message: String, offerDashboard: Bool) {
        // Never modal: see AlertPresenting.
        _ = presenter.present(AlertSpec(message: message, buttons: offerDashboard ? ["OK", "Open Dashboard"] : ["OK"])) { [weak self] index in
            if index == 1 { self?.window.show() }
        }
    }

    private func toggleLogin() {
        do { try LoginItem.toggle() } catch { alert("Open at Login failed: \(error.localizedDescription)", offerDashboard: false) }
    }

    // MARK: Log window

    private func showLog() {
        let text = supervisor?.diagnostics.text ?? ""
        let scroll = NSTextView.scrollableTextView()
        if let view = scroll.documentView as? NSTextView {
            view.isEditable = false
            view.font = .monospacedSystemFont(ofSize: 12, weight: .regular)
            view.string = text.isEmpty ? "(no output)" : text
        }
        let log = logWindow ?? NSWindow(contentRect: NSRect(x: 0, y: 0, width: 720, height: 420),
                                        styleMask: [.titled, .closable, .resizable], backing: .buffered, defer: false)
        log.title = "Stackfork Dashboard Log"
        log.isReleasedWhenClosed = false
        log.contentView = scroll
        logWindow = log
        log.center()
        log.makeKeyAndOrderFront(nil)
        NSApp.activate()
    }

    // MARK: Quit (D7)

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        guard let supervisor else { return .terminateNow }
        if quit == nil {
            quit = QuitCoordinator(supervisor: supervisor, presenter: presenter) {
                Task { @MainActor in NSApp.reply(toApplicationShouldTerminate: true) } // never inside applicationShouldTerminate
            }
            quit?.begin()
        }
        return .terminateLater
    }

    // MARK: Main menu: App, Edit and Window, so Command-C and Command-V work in the web view

    private func buildMainMenu() {
        let main = NSMenu()
        func submenu(_ title: String, _ items: [NSMenuItem]) {
            let parent = NSMenuItem(title: title, action: nil, keyEquivalent: "")
            let menu = NSMenu(title: title)
            items.forEach(menu.addItem)
            parent.submenu = menu
            main.addItem(parent)
        }
        func entry(_ title: String, _ action: Selector, _ key: String, _ modifiers: NSEvent.ModifierFlags = .command) -> NSMenuItem {
            let item = NSMenuItem(title: title, action: action, keyEquivalent: key)
            item.keyEquivalentModifierMask = modifiers
            return item
        }
        submenu("Stackfork", [entry("Quit Stackfork", #selector(NSApplication.terminate(_:)), "q")])
        submenu("Edit", [
            entry("Undo", Selector(("undo:")), "z"),
            entry("Redo", Selector(("redo:")), "z", [.command, .shift]),
            .separator(),
            entry("Cut", #selector(NSText.cut(_:)), "x"),
            entry("Copy", #selector(NSText.copy(_:)), "c"),
            entry("Paste", #selector(NSText.paste(_:)), "v"),
            entry("Select All", #selector(NSText.selectAll(_:)), "a"),
        ])
        submenu("Window", [
            entry("Minimize", #selector(NSWindow.performMiniaturize(_:)), "m"),
            entry("Close", #selector(NSWindow.performClose(_:)), "w"),
        ])
        NSApp.mainMenu = main
    }
}
