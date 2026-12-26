import AppKit
import Foundation
import Testing
@testable import Stackfork

/// What the dashboard sends for a machine with every kind of branch. A Go test
/// writes the same file (TestTreeAsData), so the two sides agree on it.
enum Example {
    static let repository = Sources.dir.appendingPathComponent("../../../..").standardizedFileURL
    static let json = try! String(contentsOf: repository.appendingPathComponent("internal/dashboard/testdata/environments.fixture.json"), encoding: .utf8)

    static func decode(_ json: String = json) throws -> EnvironmentsResponse {
        try JSONDecoder().decode(EnvironmentsResponse.self, from: Data(json.utf8))
    }

    /// The bundle of the app has the fonts. The tests take them from the page.
    static func registerFonts() { Typeface.register(in: repository.appendingPathComponent("internal/dashboard/static/fonts")) }

    /// One branch in one repository, with the rest of its JSON as given.
    static func branch(docker: String = "running", node: String = "on", view: String, buttons: String = "") throws -> MenuModel.Row {
        let json = #"{"running":0,"total":1,"docker":"\#(docker)","repos":[{"name":"x","path":"/x","summary":"","branches":[{"project":"sf-x","branch":"main","node":"\#(node)","view":{\#(view)},"buttons":[\#(buttons)]}]}]}"#
        return try #require(model { $0.answer = try decode(json) }.trees.first?.rows.first)
    }

    static func model() -> MenuModel { model { _ in } }

    static func model(_ change: (inout MenuState) throws -> Void) rethrows -> MenuModel {
        var state = MenuState()
        state.dashboard = .ready
        state.answer = try? decode()
        state.shortcut = "⌃⌥⌘S"
        try change(&state)
        return MenuModel(state)
    }
}

@Suite struct MenuModelTests {
    let model = Example.model()

    @Test func theTreeIsTheOneOfThePage() {
        #expect(model.status == .init(glyph: .dot, tone: .ok, text: "3 of 11 running"))
        #expect(model.engine == .init(docker: "Docker running", proxy: "Proxy :8088"))
        #expect(model.notice == nil && !model.needsYou)
        #expect(model.trees.map(\.name) == ["acme-web", "acme-api", "notes"])
        #expect(model.trees.map(\.summary) == ["2 of 5 running", "1 of 5 running", "Stopped"])
        #expect(model.trees.map(\.folded.count) == [0, 4, 0])
        let web = model.trees[0]
        #expect(web.rows.map(\.name) == ["main", "feature/checkout-with-a-very-long-branch-name", "fix/login", "fix/upload", "spike/search"])
        #expect(web.rows.map(\.lane) == [0, 1, 2, 3, 4])
        #expect(web.rows.map(\.node) == ["on", "on", "on", "on", "sleep"])
        #expect(web.rows.map(\.status.text) == ["Running", "Partial", "Running", "Starting…", "Sleeping"])
        #expect(web.rows.map(\.status.glyph) == [.dot, .half, .dot, .arc, .moon])
        #expect(web.rows.map(\.status.tone) == [.ok, .attention, .ok, .busy, .off])
        #expect(web.rows.map(\.reason) == [nil, "db is down", nil, "step 3 of 5", nil])
        #expect(web.rows.map(\.problem) == [nil, nil, "Seed failed", nil, nil])
        #expect(web.rows[2].spoken == "fix/login, Running, Seed failed")
        #expect(model.trees[2].rows[0].status == .init(glyph: .ring, tone: .off, text: "Stopped"))
        #expect(model.foot.map(\.title) == ["Open dashboard", "Start a branch", "Quit stackfork"])
        #expect(model.foot.map(\.shortcut) == ["⌃⌥⌘S", nil, "⌘Q"])
    }

    @Test func aRowHasTheButtonsThatTheMenuCanDo() throws {
        let rows = model.trees[0].rows
        let app = try #require(URL(string: "http://acme-web.localhost:8088/")), wake = try #require(URL(string: "http://acme-web-spike-search.localhost:8088/"))
        #expect(rows[0].buttons.map(\.command) == [.visit(app), .run(.down, project: "sf-acme-web-main")], "the page has Restart")
        #expect(rows[0].buttons.map(\.word) == [false, false])
        #expect(rows[1].buttons.map(\.title) == ["Start", "Stop"])
        #expect(rows[1].buttons.map(\.word) == [true, false], "what to do first has its word")
        #expect(rows[3].buttons.isEmpty, "the page shows a run in progress")
        #expect(rows[4].buttons.map(\.command) == [.visit(wake), .more(project: "sf-acme-web-spike-search")], "two actions have no button of their own")
        #expect(rows[4].actions.map(\.title) == ["Wake", "Start manually", "Stop and disable wake"])
        #expect(model.actions(of: "sf-acme-web-spike-search") == rows[4].actions)
    }

    @Test func anActionOnItsWayTakesTheButtonsAway() {
        let m = Example.model { $0.pending = ["sf-acme-web-main": .down, "sf-notes-main": .up, "sf-acme-web-fix-login": .down] }
        let main = m.trees[0].rows[0], login = m.trees[0].rows[2], notes = m.trees[2].rows[0]
        #expect([main.status.text, login.status.text, notes.status.text] == ["Stopping…", "Stopping…", "Starting…"])
        #expect(main.status.tone == .busy && main.buttons.isEmpty && main.actions.isEmpty)
        #expect(login.problem == nil, "the row says one thing at a time")
        let upload = Example.model { $0.pending = ["sf-acme-web-fix-upload": .up] }.trees[0].rows[3]
        #expect(upload.status.text == "Starting…" && upload.reason == "step 3 of 5", "the dashboard knows how far it is")
    }

    @Test func aSilentDockerKeepsTheTreeAndBlocksWhatNeedsIt() throws {
        let blocked = #""blocked":"Docker does not answer","#
        let sleeping = try Example.branch(docker: "silent", node: "sleep", view: #""state":"sleeping","tone":"off","glyph":"○","label":"Sleeping",\#(blocked)"actions":[{"id":"wake","label":"Wake","url":"http://x.localhost"},{"id":"up","label":"Start manually"}]"#, buttons: #""wake""#)
        #expect(sleeping.buttons.map(\.enabled) == [false, true], "a look at the other actions needs nothing")
        #expect(sleeping.buttons.first?.help == "Docker does not answer")
        #expect(sleeping.actions.map(\.enabled) == [false, false])
        let local = try Example.branch(docker: "silent", view: #""state":"unknown","tone":"attention","glyph":"?","label":"Unknown",\#(blocked)"actions":[{"id":"open","label":"Open App","url":"http://x.localhost:3000"}]"#, buttons: #""open""#)
        #expect(local.buttons.map(\.enabled) == [true], "a local app needs no Docker")
        #expect(local.status == .init(glyph: .ask, tone: .neutral, text: "Unknown"))
    }

    @Test func onlyAWebAddressCanBeVisited() throws {
        let row = try Example.branch(view: #""state":"sleeping","tone":"off","glyph":"○","label":"Sleeping","actions":[{"id":"wake","label":"Wake","url":"file:///etc/passwd"},{"id":"open","label":"Open App"}]"#, buttons: #""wake","open""#)
        #expect(row.buttons.isEmpty && row.actions.isEmpty)
    }

    // MARK: What is wrong with the whole thing

    @Test func theDashboardStopped() {
        let m = Example.model { $0.dashboard = .stopped(reason: "port in use"); $0.usedDefaultPath = true }
        #expect(m.needsYou)
        #expect(m.status == .init(glyph: .ring, tone: .off, text: "Stopped"))
        #expect(m.trees.isEmpty && m.engine == nil, "what it knew is old")
        #expect(m.notice?.title == "The dashboard stopped")
        #expect(m.notice?.text == "It failed 6 times in a row, so stackfork stopped trying. Your environments still run. The login shell did not answer, so the dashboard uses a default PATH.")
        #expect(m.notice?.detail == "port in use")
        #expect(m.notice?.buttons.map(\.command) == [.restartDashboard, .showLog])
        #expect(m.foot.map(\.command) == [.openDashboard, .quit])
    }

    @Test func theDashboardOnItsWay() {
        #expect(Example.model { $0.dashboard = .starting }.status.text == "Starting…")
        #expect(Example.model { $0.dashboard = .starting }.trees.isEmpty)
        let again = Example.model { $0.dashboard = .restarting(at: 9) }
        #expect(again.status.text == "Restarting…" && !again.needsYou, "it comes back by itself")
        #expect(again.notice?.buttons.map(\.command) == [.showLog])
        let first = Example.model { $0.answer = nil }
        #expect(first.status == .init(glyph: .arc, tone: .busy, text: "Checking Docker…"))
        #expect(first.trees.isEmpty && first.engine == nil && first.notice == nil)
    }

    @Test func anAppWithoutItsHelper() {
        let m = Example.model { $0.dashboard = .idle; $0.incomplete = true }
        #expect(m.needsYou && m.status.text == "Not complete")
        #expect(m.notice?.buttons.isEmpty == true, "there is nothing to restart")
    }

    @Test func aDashboardThatDoesNotAnswer() {
        #expect(Example.model { $0.missed = 1 }.notice == nil, "one miss is a slow moment")
        let m = Example.model { $0.missed = 2 }
        #expect(m.notice?.title == "The dashboard does not answer")
        #expect(!m.trees.isEmpty)
        #expect(Example.model { $0.missed = 2; $0.answer = nil }.notice?.text == "The menu has nothing to show yet.")
    }

    @Test func dockerAndTheProxy() throws {
        func with(_ parts: String) throws -> MenuModel { try Example.model { $0.answer = try Example.decode("{\(parts),\"repos\":[]}") } }
        let idle = try with(#""running":0,"total":2,"docker":"idle""#)
        #expect(idle.engine == .init(docker: "Docker idle", proxy: "Proxy stopped"))
        #expect(idle.status == .init(glyph: .ring, tone: .off, text: "0 of 2 running"))
        #expect(try with(#""running":0,"total":0,"docker":"running""#).status.text == "No environments yet")
        #expect(Example.model { $0.usedDefaultPath = true }.engine?.docker == "Docker running (using a default PATH)")

        let answer = try Example.decode(#"{"running":0,"total":2,"docker":"silent","proxy_port":80,"repos":[]}"#)
        let silent = Example.model { $0.answer = answer; $0.dockerApp = URL(fileURLWithPath: "/Applications/OrbStack.app") }
        #expect(silent.status == .init(glyph: .slash, tone: .failed, text: "Not answering"))
        #expect(silent.engine == nil && silent.notice?.tone == .failed)
        #expect(silent.notice?.buttons.map(\.title) == ["Open OrbStack"])
        #expect(Example.model { $0.answer = answer; $0.usedDefaultPath = true }.notice?.text.hasSuffix("uses a default PATH.") == true, "it can be why Docker is not found")
        #expect(Example.model { $0.answer = answer }.notice?.buttons.isEmpty == true)
    }

    @Test func dockerHasAnAppOnlyWhenThereIsOne() {
        let orb = URL(fileURLWithPath: "/Applications/OrbStack.app"), docker = URL(fileURLWithPath: "/Applications/Docker.app")
        #expect(DockerApp.installed { $0 == "dev.kdrag0n.MacVirt" ? orb : nil } == orb)
        #expect(DockerApp.installed { $0 == "dev.kdrag0n.MacVirt" ? orb : $0 == "com.docker.docker" ? docker : nil } == nil)
        #expect(DockerApp.installed { _ in nil } == nil)
    }

    // MARK: The keyboard and the pointer

    /// The names of the places that some keys go through.
    func walk(_ model: MenuModel, _ keys: [MenuKey], from start: MenuModel.Cursor? = nil) -> [String] {
        var at = start
        return keys.map { key in
            at = model.cursor(after: key, from: at)
            return at.map { cursor in
                let place = cursor.button.map { "#\(model.spoken(at: .init(line: cursor.line, button: $0)))" } ?? ""
                return "\(cursor.line)\(place)"
            } ?? "-"
        }
    }

    @Test func upAndDownGoThroughEveryLineAndAround() throws {
        #expect(walk(model, [.down, .down]) == [#"row("sf-acme-web-main")"#, #"row("sf-acme-web-feature-checkout-with-a-very-long-branch-name")"#])
        let quit = "foot(Stackfork.MenuCommand.quit)", start = "foot(Stackfork.MenuCommand.startBranch)", dashboard = "foot(Stackfork.MenuCommand.openDashboard)"
        #expect(walk(model, [.up, .up, .up, .up, .up]) == [quit, start, dashboard, #"row("sf-notes-main")"#, #"fold("/src/acme-api")"#])
        #expect(walk(model, [.up, .down, .down]) == [quit, "head#Settings", #"row("sf-acme-web-main")"#])
        let open = Example.model { $0.unfolded = ["/src/acme-api"] }
        #expect(walk(open, [.down], from: .init(line: .fold("/src/acme-api"))) == [#"row("sf-acme-api-chore-upgrade-1")"#])
        let stopped = Example.model { $0.dashboard = .stopped(reason: "x") }
        let restart = "notice#Restart dashboard", log = "notice#Show log"
        #expect(walk(stopped, [.down, .right, .right, .left, .left, .down]) == [restart, log, log, restart, restart, dashboard])
    }

    @Test func leftAndRightGoThroughTheButtonsOfALine() {
        let row = #"row("sf-acme-web-main")"#
        #expect(walk(model, [.left, .right]) == ["-", "-"], "nothing is selected yet")
        #expect(walk(model, [.down, .right, .right, .right, .left, .left, .left]) == [row, row + "#Open App", row + "#Stop", row + "#Stop", row + "#Open App", row, row])
        #expect(walk(model, [.right], from: .init(line: .foot(.quit))) == ["foot(Stackfork.MenuCommand.quit)"])
        let asleep = MenuModel.Line.row("sf-acme-web-spike-search")
        #expect(walk(model, [.right, .right], from: .init(line: asleep)).last?.hasSuffix("#More actions") == true, "the keyboard reaches every action")
    }

    @Test func returnDoesWhatTheKeyboardIsOn() throws {
        let main = MenuModel.Line.row("sf-acme-web-main"), stop = MenuCommand.run(.down, project: "sf-acme-web-main")
        #expect(model.command(at: .init(line: main)) == .show(project: "sf-acme-web-main"))
        #expect(model.command(at: .init(line: main, button: stop)) == stop)
        #expect(model.command(at: .init(line: .fold("/src/acme-api"))) == .fold(repo: "/src/acme-api"))
        #expect(model.command(at: .init(line: .head, button: .settings)) == .settings)
        #expect(model.command(at: .init(line: .foot(.startBranch))) == .startBranch)
        #expect(model.command(at: .init(line: .row("sf-gone"))) == nil)
        #expect(model.spoken(at: .init(line: main, button: stop)) == "Stop")
        #expect(model.spoken(at: .init(line: .fold("/src/acme-api"))) == "4 stopped branches of acme-api")
    }

    /// Another command never takes the place of the one that the keyboard is on.
    @Test func theFocusNamesItsCommand() {
        let main = MenuModel.Line.row("sf-acme-web-main"), notes = MenuModel.Line.row("sf-notes-main")
        let stop = MenuCommand.run(.down, project: "sf-acme-web-main"), start = MenuCommand.run(.up, project: "sf-notes-main")
        #expect(model.settled(.init(line: main, button: stop)) == .init(line: main, button: stop))
        let busy = Example.model { $0.pending = ["sf-acme-web-main": .down, "sf-notes-main": .up] }
        #expect(busy.settled(.init(line: main, button: stop)) == .init(line: main), "Stop is on its way: the row has the focus")
        #expect(busy.settled(.init(line: notes, button: start)) == .init(line: notes))
        // it started: Stop is where Start was
        let json = Example.json.replacingOccurrences(of: #""project": "sf-notes-main""#, with: #""project": "sf-old""#).replacingOccurrences(of: #""project": "sf-acme-web-main""#, with: #""project": "sf-notes-main""#)
        let started = Example.model { $0.answer = try! Example.decode(json) }
        #expect(started.settled(.init(line: notes, button: start)) == .init(line: notes))
        // Start a branch goes away while the dashboard restarts: Quit is where it was
        let restarting = Example.model { $0.dashboard = .restarting(at: 1) }
        #expect(restarting.settled(.init(line: .foot(.startBranch))) == nil)
        #expect(restarting.settled(.init(line: .foot(.quit))) == .init(line: .foot(.quit)))
        let stopped = Example.model { $0.dashboard = .stopped(reason: "x") }
        #expect(stopped.settled(.init(line: .notice, button: .restartDashboard)) != nil)
        #expect(restarting.settled(.init(line: .notice, button: .restartDashboard)) == nil, "not Show log, which is where it was")
        #expect(model.settled(.init(line: .row("sf-gone"))) == nil)
    }

    @Test func aBlockedButtonDoesNothing() throws {
        let json = #"{"running":0,"total":1,"docker":"silent","repos":[{"name":"x","path":"/x","summary":"","branches":[{"project":"sf-x","branch":"main","node":"off","view":{"state":"stopped","tone":"off","glyph":"○","label":"Stopped","blocked":"Docker does not answer","actions":[{"id":"up","label":"Start"}]},"buttons":["up"]}]}]}"#
        let m = try Example.model { $0.answer = try Example.decode(json) }
        let start = MenuModel.Cursor(line: .row("sf-x"), button: .run(.up, project: "sf-x"))
        #expect(m.command(at: start) == nil)
        #expect(m.spoken(at: start) == "Start, dimmed")
    }

    @Test func thePointerIsOnALineOrOnItsButton() {
        let line = MenuModel.Cursor(line: .row("sf-acme-web-main")), stop = MenuModel.Cursor(line: line.line, button: .run(.down, project: "sf-acme-web-main"))
        let gear = MenuModel.Cursor(line: .head, button: .settings)
        #expect(model.cursor(from: nil, pointer: line, isOver: true) == line)
        #expect(model.cursor(from: line, pointer: stop, isOver: true) == stop)
        #expect(model.cursor(from: stop, pointer: stop, isOver: false) == line)
        #expect(model.cursor(from: stop, pointer: line, isOver: false) == nil, "it left both, and the line said it first")
        #expect(model.cursor(from: nil, pointer: stop, isOver: false) == nil)
        #expect(model.cursor(from: gear, pointer: gear, isOver: false) == nil)
        let other = MenuModel.Cursor(line: .foot(.quit))
        #expect(model.cursor(from: other, pointer: line, isOver: false) == other, "the next line said first that it has the pointer")
    }

    @MainActor
    @Test func theKeysOfTheMenu() throws {
        func key(_ code: Int, _ text: String = "", _ modifiers: NSEvent.ModifierFlags = []) throws -> MenuKey? {
            MenuKey(try #require(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: modifiers, timestamp: 0, windowNumber: 0, context: nil,
                                                  characters: text, charactersIgnoringModifiers: text, isARepeat: false, keyCode: UInt16(code))))
        }
        #expect(try [126, 125, 123, 124, 36, 76, 49, 53, 48].map { try key($0) } == [.up, .down, .left, .right, .enter, .enter, .enter, .escape, .down])
        #expect(try key(48, "\t", .shift) == .up)
        #expect(try key(12, "q", .command) == .quit)
        #expect(try key(13, "w", .command) == .escape)
        #expect(try key(12, "q") == nil)
        #expect(try key(125, "", .command) == nil, "a shortcut of the system is not for the menu")
    }

    @Test func installLocationRule() {
        #expect(InstallLocation.allowsLoginItem(bundlePath: "/Applications/Stackfork.app", home: "/Users/x"))
        #expect(InstallLocation.allowsLoginItem(bundlePath: "/Users/x/Applications/Stackfork.app", home: "/Users/x"))
        #expect(!InstallLocation.allowsLoginItem(bundlePath: "/Volumes/Stackfork/Stackfork.app", home: "/Users/x"))
        #expect(!InstallLocation.allowsLoginItem(bundlePath: "/Users/x/Downloads/Stackfork.app", home: "/Users/x"))
        #expect(!InstallLocation.allowsLoginItem(bundlePath: "/private/var/folders/ab/T/AppTranslocation/1234-ABCD/d/Stackfork.app", home: "/Users/x"))
        #expect(!InstallLocation.allowsLoginItem(bundlePath: "/Applications/../tmp/Stackfork.app", home: "/Users/x"))
    }
}

extension FakeNetworkTests {
@MainActor
@Suite struct PollerTests {
    @Test func noRequestWhileClosedAndThreeInElevenSecondsOpen() async throws {
        guard case .ready(let line) = parseReadyLine(readyJSON), let endpoint = DashboardEndpoint(line) else { return }
        FakeURLProtocol.reset { _ in (200, Data(Example.json.utf8)) }
        let api = APIClient(endpoint: endpoint, session: FakeURLProtocol.session())
        let clock = ManualScheduler()
        let poller = MenuPoller(scheduler: clock) { Task { _ = try? await api.fetchEnvironments() } }
        clock.advance(by: 60)
        try await Task.sleep(nanoseconds: 100_000_000)
        #expect(FakeURLProtocol.recorded.isEmpty)
        poller.menuOpened()
        clock.advance(by: 11)
        try await Task.sleep(nanoseconds: 300_000_000)
        #expect(FakeURLProtocol.recorded.count == 3)
        poller.menuClosed()
        clock.advance(by: 60)
        try await Task.sleep(nanoseconds: 100_000_000)
        #expect(FakeURLProtocol.recorded.count == 3)
    }
}
}
