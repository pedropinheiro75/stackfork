import Foundation

/// What a person can do in the menu.
enum MenuCommand: Hashable {
    case openDashboard, startBranch, settings, close, quit
    /// The dashboard, at one branch.
    case show(project: String)
    /// The actions of a branch that have no button, in a menu.
    case more(project: String)
    /// Sent to the dashboard.
    case run(InstanceAction, project: String)
    /// Opened in the browser: the running app, or the address that wakes a branch.
    case visit(URL)
    /// Opens or closes the line that the stopped branches of a repository share.
    case fold(repo: String)
    case restartDashboard, showLog
    case openDocker(URL)
    case toggleLogin, approveLogin
}

/// The keys of the menu.
enum MenuKey {
    case up, down, left, right, enter, escape, quit
}

/// What the app knows. `MenuModel` turns it into what the menu shows.
struct MenuState: Equatable {
    var dashboard: Supervisor.State = .idle
    /// The app has no helper, so there is no dashboard to start.
    var incomplete = false
    var usedDefaultPath = false
    var answer: EnvironmentsResponse?
    /// Requests in a row without an answer. One is a slow moment.
    var missed = 0
    /// The actions that the app sent and that still run, by project.
    var pending: [String: InstanceAction] = [:]
    /// The repositories whose stopped branches show, by path.
    var unfolded: Set<String> = []
    /// The app that runs Docker, when this Mac has only one.
    var dockerApp: URL?
    /// The label of the global shortcut, when it works.
    var shortcut: String?
}

/// What the menu shows, as plain values (D10). `MenuView` only draws it.
struct MenuModel: Equatable {
    enum Tone: String { case ok, busy, attention, failed, off, neutral }

    /// The shape of a state: colour is never its only sign.
    enum Glyph { case dot, half, arc, ring, moon, slash, ask }

    struct Status: Equatable {
        let glyph: Glyph
        let tone: Tone
        let text: String
    }

    /// The names are SF Symbols.
    enum Icon: String {
        case start = "play", wake = "bolt", open = "arrow.up.right", stop = "square"
        case more = "ellipsis", dashboard = "laptopcomputer", add = "plus", quit = "xmark", settings = "gearshape"
    }

    struct Button: Equatable {
        let title: String
        var icon: Icon?
        let command: MenuCommand
        /// Without its word it is an icon, and the title is its name.
        var word = true
        var enabled = true
        /// Why it is disabled.
        var help: String?
        var shortcut: String?
    }

    struct Notice: Equatable {
        let tone: Tone
        let title: String
        let text: String
        var detail: String?
        var buttons: [Button] = []
    }

    /// The line about what every branch needs.
    struct Engine: Equatable {
        let docker: String
        let proxy: String
    }

    struct Row: Equatable {
        let project: String
        let name: String
        /// The number of its colour. The trunk is 0.
        let lane: Int
        /// `on`, `sleep` or `off`.
        let node: String
        let status: Status
        let problem: String?
        let reason: String?
        /// Shown while the pointer or the keyboard is on the row.
        let buttons: [Button]
        /// Everything that the menu can do with the branch.
        let actions: [Button]

        /// The row in one sentence, for VoiceOver.
        var spoken: String { [name, status.text, problem, reason].compactMap { $0 }.joined(separator: ", ") }
    }

    struct Tree: Equatable {
        let path: String
        let name: String
        let summary: String
        let rows: [Row]
        /// Stopped branches that share one line.
        let folded: [Row]
        let isUnfolded: Bool
    }

    /// A line that the keyboard can reach.
    enum Line: Hashable {
        case head, notice, row(String), fold(String), foot(MenuCommand)
    }

    /// Where the pointer or the keyboard is: on a line, or on one of its buttons.
    /// It names what it is on and not the place: after a change another command
    /// can have the same place, and Return must not run that one.
    struct Cursor: Equatable {
        var line: Line
        var button: MenuCommand?
        var byKeyboard = false
    }

    let status: Status
    let notice: Notice?
    let engine: Engine?
    let trees: [Tree]
    let foot: [Button]
    static let settings = Button(title: "Settings", icon: .settings, command: .settings, word: false)

    /// The dashboard does not come back by itself. The icon in the menu bar has a dot.
    let needsYou: Bool

    init(_ state: MenuState) {
        var ready = false
        needsYou = if case .stopped = state.dashboard { true } else { state.incomplete }
        switch state.dashboard {
        case _ where state.incomplete: status = Status(glyph: .slash, tone: .failed, text: "Not complete")
        case .idle, .starting: status = Status(glyph: .arc, tone: .busy, text: "Starting…")
        case .restarting: status = Status(glyph: .arc, tone: .busy, text: "Restarting…")
        case .quitting: status = Status(glyph: .arc, tone: .busy, text: "Quitting…")
        case .stopped: status = Status(glyph: .ring, tone: .off, text: "Stopped")
        case .ready:
            ready = true
            status = Self.count(state.answer)
        }
        let answer = ready ? state.answer : nil
        notice = Self.notice(state, answer)
        engine = answer.flatMap { $0.docker == "silent" ? nil : Self.engine($0, state) }
        trees = (answer?.repos ?? []).map { repo in
            Tree(path: repo.path, name: repo.name, summary: repo.summary,
                 rows: repo.branches.map { Self.row($0, pending: state.pending[$0.project]) },
                 folded: (repo.folded ?? []).map { Self.row($0, pending: state.pending[$0.project]) },
                 isUnfolded: state.unfolded.contains(repo.path))
        }
        var foot = [Button(title: "Open dashboard", icon: .dashboard, command: .openDashboard, shortcut: state.shortcut)]
        if ready { foot.append(Button(title: "Start a branch", icon: .add, command: .startBranch)) }
        foot.append(Button(title: "Quit stackfork", icon: .quit, command: .quit, shortcut: "⌘Q"))
        self.foot = foot
    }

    private static func count(_ answer: EnvironmentsResponse?) -> Status {
        guard let answer else { return Status(glyph: .arc, tone: .busy, text: "Checking Docker…") }
        if answer.docker == "silent" { return Status(glyph: .slash, tone: .failed, text: "Not answering") }
        if answer.total == 0 { return Status(glyph: .ring, tone: .off, text: "No environments yet") }
        return Status(glyph: answer.running > 0 ? .dot : .ring, tone: answer.running > 0 ? .ok : .off,
                      text: "\(answer.running) of \(answer.total) running")
    }

    private static func engine(_ answer: EnvironmentsResponse, _ state: MenuState) -> Engine {
        Engine(docker: (answer.docker == "idle" ? "Docker idle" : "Docker running") + (state.usedDefaultPath ? " (using a default PATH)" : ""),
               proxy: answer.proxyPort.map { "Proxy :\($0)" } ?? "Proxy stopped")
    }

    private static func notice(_ state: MenuState, _ answer: EnvironmentsResponse?) -> Notice? {
        let log = Button(title: "Show log", command: .showLog)
        // it can be why the dashboard does not find a tool, Docker too
        let path = state.usedDefaultPath ? " The login shell did not answer, so the dashboard uses a default PATH." : ""
        switch state.dashboard {
        case _ where state.incomplete:
            return Notice(tone: .failed, title: "This app is not complete",
                          text: "It has no stackfork helper, so the dashboard cannot start. Install the app again.")
        case .stopped(let reason):
            return Notice(tone: .attention, title: "The dashboard stopped",
                          text: "It failed \(Supervisor.Config().backoff.count + 1) times in a row, so stackfork stopped trying. Your environments still run." + path,
                          detail: reason, buttons: [Button(title: "Restart dashboard", command: .restartDashboard), log])
        case .restarting:
            return Notice(tone: .attention, title: "The dashboard stopped",
                          text: "It starts again in a moment. Your environments still run." + path, buttons: [log])
        case .ready where state.missed > 1:
            return Notice(tone: .attention, title: "The dashboard does not answer",
                          text: answer == nil ? "The menu has nothing to show yet." : "You see the last state that it sent.", buttons: [log])
        case .ready where answer?.docker == "silent":
            let app = state.dockerApp.map { Button(title: "Open \($0.deletingPathExtension().lastPathComponent)", command: .openDocker($0)) }
            return Notice(tone: .failed, title: "Docker does not answer",
                          text: "A branch that may still run shows as Unknown. Start and Wake wait until Docker is back." + path, buttons: [app].compactMap { $0 })
        default:
            return nil
        }
    }

    // MARK: A branch, as the dashboard decided it

    private static func row(_ branch: EnvironmentsResponse.Branch, pending: InstanceAction?) -> Row {
        let view = branch.view
        // during a run the dashboard knows more: it has the step
        let pending = view.state == "starting" ? nil : pending
        var actions: [Button] = [], shown: [String: Button] = [:]
        for action in view.actions ?? [] {
            guard var button = button(action, of: branch) else { continue }
            actions.append(button)
            button.word = action.id == "up" || action.id == "wake"
            if shown[action.id] == nil { shown[action.id] = button }
        }
        var buttons = (branch.buttons ?? []).compactMap { shown[$0] }
        if actions.contains(where: { action in !buttons.contains { $0.command == action.command } }) {
            buttons.append(Button(title: "More actions", icon: .more, command: .more(project: branch.project), word: false))
        }
        var status = Status(glyph: glyph(view), tone: view.state == "unknown" ? .neutral : Tone(rawValue: view.tone) ?? .neutral, text: view.label)
        if let pending { status = Status(glyph: .arc, tone: .busy, text: pending == .up ? "Starting…" : "Stopping…") }
        return Row(project: branch.project, name: branch.branch, lane: branch.lane ?? 0, node: branch.node, status: status,
                   problem: pending == nil ? view.problem : nil, reason: pending == nil ? view.reason : nil,
                   buttons: pending == nil ? buttons : [], actions: pending == nil ? actions : [])
    }

    /// An action that the menu can do. The dashboard has the rest: a restart, a
    /// run in progress, a cleanup.
    private static func button(_ action: EnvironmentsResponse.View.Action, of branch: EnvironmentsResponse.Branch) -> Button? {
        let blocked = branch.view.blocked
        func make(_ icon: Icon, _ command: MenuCommand) -> Button {
            // an open needs no Docker
            let enabled = blocked == nil || action.id == "open"
            return Button(title: action.label, icon: icon, command: command, enabled: enabled, help: enabled ? nil : blocked)
        }
        switch action.id {
        case "up": return make(.start, .run(.up, project: branch.project))
        case "down": return make(.stop, .run(.down, project: branch.project))
        case "wake": return webURL(action.url).map { make(.wake, .visit($0)) }
        case "open": return webURL(action.url).map { make(.open, .visit($0)) }
        default: return nil
        }
    }

    private static func glyph(_ view: EnvironmentsResponse.View) -> Glyph {
        switch view.glyph {
        case "●": .dot
        case "◐": .half
        case "◔": .arc
        case "⊘": .slash
        case "○": view.state == "sleeping" ? .moon : .ring
        default: .ask
        }
    }

    private static func webURL(_ text: String?) -> URL? {
        guard let text, let url = URL(string: text), url.scheme == "http" || url.scheme == "https" else { return nil }
        return url
    }

    // MARK: The keyboard

    private struct Stop {
        let line: Line
        /// What Return does on the line itself. Without it only the buttons count.
        var command: MenuCommand?
        var buttons: [Button] = []
    }

    private var stops: [Stop] {
        var all = [Stop(line: .head, buttons: [Self.settings])]
        if let notice, !notice.buttons.isEmpty { all.append(Stop(line: .notice, buttons: notice.buttons)) }
        for tree in trees {
            func add(_ rows: [Row]) { all += rows.map { Stop(line: .row($0.project), command: .show(project: $0.project), buttons: $0.buttons) } }
            add(tree.rows)
            if !tree.folded.isEmpty { all.append(Stop(line: .fold(tree.path), command: .fold(repo: tree.path))) }
            if tree.isUnfolded { add(tree.folded) }
        }
        return all + foot.map { Stop(line: .foot($0.command), command: $0.command) }
    }

    /// The place of the keyboard after a key. Up and down go from line to line
    /// and around. Left and right go through the buttons of a line.
    func cursor(after key: MenuKey, from cursor: Cursor?) -> Cursor? {
        let stops = self.stops
        func enter(_ index: Int) -> Cursor {
            let stop = stops[(index + stops.count) % stops.count]
            return Cursor(line: stop.line, button: stop.command == nil ? stop.buttons.first?.command : nil, byKeyboard: true)
        }
        guard let cursor, let at = stops.firstIndex(where: { $0.line == cursor.line }) else {
            switch key {
            case .down: return enter(1) // the settings are above the first line
            case .up: return enter(-1)
            default: return nil
            }
        }
        let buttons = stops[at].buttons.map(\.command), place = cursor.button.flatMap(buttons.firstIndex)
        var next = cursor
        next.byKeyboard = true
        switch key {
        case .down: return enter(at + 1)
        case .up: return enter(at - 1)
        case .right where !buttons.isEmpty: next.button = buttons[min(place.map { $0 + 1 } ?? 0, buttons.count - 1)]
        case .left: next.button = place.flatMap { $0 > 0 ? buttons[$0 - 1] : stops[at].command == nil ? buttons[0] : nil }
        default: break
        }
        return next
    }

    /// The place of the pointer. A button is inside its line, and the two say in
    /// any order that the pointer left them.
    func cursor(from cursor: Cursor?, pointer place: Cursor, isOver: Bool) -> Cursor? {
        if isOver { return place }
        guard let cursor, cursor.line == place.line else { return cursor }
        guard place.button != nil else { return nil }
        guard cursor.button == place.button else { return cursor }
        return stops.first { $0.line == place.line }?.command == nil ? nil : Cursor(line: place.line)
    }

    /// The same place in this model. When the button is gone the line itself has
    /// the focus, never another button.
    func settled(_ cursor: Cursor?) -> Cursor? {
        guard var cursor, let stop = stops.first(where: { $0.line == cursor.line }) else { return nil }
        guard let button = cursor.button, !stop.buttons.contains(where: { $0.command == button }) else { return cursor }
        cursor.button = nil
        return stop.command == nil ? nil : cursor
    }

    /// What VoiceOver says when the keyboard gets there.
    func spoken(at cursor: Cursor) -> String {
        if let button = button(at: cursor) { return button.enabled ? button.title : "\(button.title), dimmed" }
        switch cursor.line {
        case .row(let project): return trees.flatMap { $0.rows + $0.folded }.first { $0.project == project }?.spoken ?? ""
        case .fold(let path): return trees.first { $0.path == path }.map { "\($0.folded.count) stopped branches of \($0.name)" } ?? ""
        case .foot(let command): return foot.first { $0.command == command }?.title ?? ""
        case .head, .notice: return ""
        }
    }

    /// What Return does there.
    func command(at cursor: Cursor) -> MenuCommand? {
        guard cursor.button == nil else { return button(at: cursor).flatMap { $0.enabled ? $0.command : nil } }
        return stops.first { $0.line == cursor.line }?.command
    }

    private func button(at cursor: Cursor) -> Button? {
        stops.first { $0.line == cursor.line }?.buttons.first { $0.command == cursor.button }
    }

    /// The actions of a branch, for the menu that More actions opens.
    func actions(of project: String) -> [Button] {
        trees.flatMap { $0.rows + $0.folded }.first { $0.project == project }?.actions ?? []
    }
}

/// Fetches while the menu is open: at once, then every `interval` seconds; no
/// request while it is closed (D10).
@MainActor
final class MenuPoller {
    private let scheduler: any Scheduler
    private let interval: TimeInterval
    private let fetch: @MainActor () -> Void
    private var timer: ScheduledTask?
    private(set) var isOpen = false

    init(scheduler: any Scheduler, interval: TimeInterval = 5, fetch: @escaping @MainActor () -> Void) {
        self.scheduler = scheduler
        self.interval = interval
        self.fetch = fetch
    }

    func menuOpened() {
        guard !isOpen else { return }
        isOpen = true
        tick()
    }

    func menuClosed() {
        isOpen = false
        timer?.cancel()
        timer = nil
    }

    private func tick() {
        guard isOpen else { return }
        fetch()
        timer = scheduler.schedule(after: interval) { [weak self] in self?.tick() }
    }
}

/// Open at Login needs a stable path (D11): a quarantined app launched from
/// the DMG or Downloads runs from a translocated, read-only path.
enum InstallLocation {
    static func allowsLoginItem(bundlePath: String, home: String) -> Bool {
        let path = URL(fileURLWithPath: bundlePath).standardizedFileURL.path
        guard !path.contains("/AppTranslocation/") else { return false }
        let homeApps = URL(fileURLWithPath: home).standardizedFileURL.path + "/Applications/"
        return path.hasPrefix("/Applications/") || path.hasPrefix(homeApps)
    }
}
