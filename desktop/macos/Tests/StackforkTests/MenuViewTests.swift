import AppKit
import SwiftUI
import Testing
@testable import Stackfork

/// The menu off the screen: its size, its colours and its place under the icon.
/// With STACKFORK_SHOTS=FOLDER the tests also write what it looks like.
@MainActor
@Suite(.serialized) struct MenuViewTests {
    init() { Example.registerFonts() }

    private func draw(_ view: MenuView, dark: Bool) throws -> NSBitmapImageRep {
        let host = NSHostingView(rootView: view)
        host.appearance = NSAppearance(named: dark ? .darkAqua : .aqua)
        host.frame = NSRect(origin: .zero, size: host.fittingSize)
        host.layoutSubtreeIfNeeded()
        let size = host.bounds.size
        let image = try #require(NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int(size.width * 2), pixelsHigh: Int(size.height * 2), bitsPerSample: 8,
                                                  samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0))
        image.size = size
        host.cacheDisplay(in: host.bounds, to: image)
        return image
    }

    @Test(arguments: [true, false]) func everyState(dark: Bool) throws {
        let answer = try Example.decode(), silent = try Example.decode(Example.json.replacingOccurrences(of: #""docker": "running""#, with: #""docker": "silent""#))
        let web = MenuModel.Line.row("sf-acme-web-main"), long = MenuModel.Line.row("sf-acme-web-feature-checkout-with-a-very-long-branch-name"), asleep = MenuModel.Line.row("sf-acme-web-spike-search")
        let wake = try #require(URL(string: "http://acme-web-spike-search.localhost:8088/"))
        let views: [(String, MenuView)] = [
            ("tree", MenuView(model: Example.model())),
            ("pointer", MenuView(model: Example.model(), cursor: .init(line: web))),
            ("pointer-button", MenuView(model: Example.model(), cursor: .init(line: web, button: .run(.down, project: "sf-acme-web-main")))),
            ("pointer-more", MenuView(model: Example.model(), cursor: .init(line: asleep, button: .more(project: "sf-acme-web-spike-search")))),
            ("pointer-long", MenuView(model: Example.model(), cursor: .init(line: long))),
            ("keyboard", MenuView(model: Example.model(), cursor: .init(line: web, byKeyboard: true))),
            ("keyboard-button", MenuView(model: Example.model(), cursor: .init(line: asleep, button: .visit(wake), byKeyboard: true))),
            ("unfolded", MenuView(model: Example.model { $0.unfolded = ["/src/acme-api"] }, cursor: .init(line: .fold("/src/acme-api")))),
            ("scrolls", MenuView(model: Example.model { $0.unfolded = ["/src/acme-api"] }, room: 200)),
            ("pending", MenuView(model: Example.model { $0.pending = ["sf-acme-web-main": .down] })),
            ("first", MenuView(model: Example.model { $0.answer = nil })),
            ("stopped", MenuView(model: Example.model { $0.dashboard = .stopped(reason: "the dashboard exited before it was ready (status 1)"); $0.usedDefaultPath = true })),
            ("restarting", MenuView(model: Example.model { $0.dashboard = .restarting(at: 1) })),
            ("incomplete", MenuView(model: Example.model { $0.dashboard = .idle; $0.incomplete = true })),
            ("silent", MenuView(model: Example.model { $0.answer = silent; $0.dockerApp = URL(fileURLWithPath: "/Applications/Docker.app") })),
            ("many-states", MenuView(model: Example.model {
                $0.usedDefaultPath = true
                $0.answer = try! Example.decode(Example.json.replacingOccurrences(of: "2 of 5 running", with: "1 partial, 1 not confirmed, 1 starting, 1 sleeping, 3 stopped"))
            })),
            ("no-answer", MenuView(model: Example.model { $0.answer = answer; $0.missed = 2 })),
            ("empty", MenuView(model: Example.model { $0.answer = try! Example.decode(#"{"running":0,"total":0,"docker":"running","repos":[]}"#) })),
        ]
        for (name, view) in views {
            let image = try draw(view, dark: dark)
            #expect(image.size.width == MenuView.width, "\(name)")
            #expect(image.size.height > 100, "\(name)")
            if let folder = ProcessInfo.processInfo.environment["STACKFORK_SHOTS"] {
                try image.representation(using: .png, properties: [:])?.write(to: URL(fileURLWithPath: folder).appendingPathComponent("menu-\(name)-\(dark ? "dark" : "light").png"))
            }
        }
    }
}

/// An animation of SwiftUI that never ends takes a whole core, also in a window
/// that is closed. Core Animation turns the arc of a busy branch instead.
@Test func nothingInTheMenuDrawsWithoutEnd() throws {
    let text = try String(contentsOf: Sources.file("MenuView.swift"), encoding: .utf8)
    #expect(!text.contains("TimelineView") && !text.contains("repeatForever"))
}

/// The panel, never on a screen.
@MainActor
@Suite(.serialized) struct MenuPanelTests {
    final class Log { var commands: [MenuCommand] = [] }
    /// A window that is in order can become the key one at a click. This one leaves the keyboard alone.
    final class QuietPanel: MenuPanel { override var canBecomeKey: Bool { false } }
    let log = Log()
    init() { Example.registerFonts() }
    let icon = NSRect(x: 1000, y: 876, width: 24, height: 24), area = NSRect(x: 0, y: 40, width: 1440, height: 836)

    private func panel(_ model: MenuModel = Example.model(), in area: NSRect? = nil) -> MenuPanel {
        let panel = MenuPanel(model: model) { [log] in log.commands.append($0) }
        panel.place(under: icon, in: area ?? self.area)
        return panel
    }

    private func press(_ code: Int, _ text: String = "", _ modifiers: NSEvent.ModifierFlags = [], isARepeat: Bool = false, on panel: MenuPanel) throws {
        let event = try #require(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: modifiers, timestamp: 0, windowNumber: 0, context: nil,
                                                  characters: text, charactersIgnoringModifiers: text, isARepeat: isARepeat, keyCode: UInt16(code)))
        if !(modifiers.contains(.command) && panel.performKeyEquivalent(with: event)) { panel.sendEvent(event) }
    }

    @Test func itHangsFromTheIconAndGrowsDown() {
        let panel = panel()
        #expect(panel.frame == NSRect(x: 832, y: 876 - 8 - 596, width: 360, height: 596))
        panel.model = Example.model { $0.unfolded = ["/src/acme-api"] }
        #expect(panel.frame == NSRect(x: 832, y: 876 - 8 - 724, width: 360, height: 724), "four rows more, and the top stays")
        panel.model = Example.model { $0.answer = nil }
        #expect(panel.frame.maxY == 868 && panel.frame.height == 150)
    }

    @Test func aLongTreeScrollsInsideTheScreen() {
        let panel = panel(in: NSRect(x: 0, y: 400, width: 1440, height: 476))
        #expect(panel.frame.minY == 408 && panel.frame.maxY == 868)
    }

    @Test func itStaysInsideTheScreen() {
        func x(_ icon: CGFloat) -> CGFloat { MenuPanel.frame(height: 100, under: NSRect(x: icon, y: 876, width: 24, height: 24), in: area).minX }
        #expect(x(1410) == 1072)
        #expect(x(0) == 8)
        // the menu bar can hide, and then the icon is above the screen
        #expect(MenuPanel.frame(height: 100, under: NSRect(x: 700, y: 900, width: 24, height: 24), in: area).maxY == 868)
    }

    @Test func theKeysWork() throws {
        let panel = panel()
        #expect(panel.canBecomeKey && !panel.hidesOnDeactivate)
        try press(125, on: panel)
        try press(36, on: panel)
        try press(124, on: panel)
        try press(124, on: panel)
        try press(36, on: panel)
        try press(53, on: panel)
        try press(12, "q", .command, on: panel)
        #expect(log.commands == [.show(project: "sf-acme-web-main"), .run(.down, project: "sf-acme-web-main"), .close, .quit])
        #expect(panel.cursor == .init(line: .row("sf-acme-web-main"), button: .run(.down, project: "sf-acme-web-main"), byKeyboard: true))
        panel.place(under: icon, in: area)
        #expect(panel.cursor == nil, "it opens with nothing selected")
        try press(36, on: panel)
        #expect(log.commands.count == 4)
    }

    @Test func aKeyThatStaysDownRunsNothingAgain() throws {
        let panel = panel()
        try press(125, on: panel)
        for _ in 0..<2 { try press(124, on: panel) }
        try press(36, on: panel)
        for _ in 0..<5 { try press(36, isARepeat: true, on: panel) }
        try press(12, "q", .command, isARepeat: true, on: panel)
        #expect(log.commands == [.run(.down, project: "sf-acme-web-main")])
        try press(125, isARepeat: true, on: panel)
        #expect(panel.cursor?.line == .row("sf-acme-web-feature-checkout-with-a-very-long-branch-name"), "it still moves")
    }

    @Test func aClickDoesWhatItIsOn() async throws {
        let panel = QuietPanel(model: Example.model()) { [log] in log.commands.append($0) }
        // clicks need a window that is in order: far outside every screen
        panel.place(under: NSRect(x: -4000, y: -4000, width: 24, height: 24), in: NSRect(x: -8000, y: -9000, width: 5000, height: 5000))
        panel.orderFrontRegardless()
        defer { panel.orderOut(nil) }
        #expect(panel.contentView?.acceptsFirstMouse(for: nil) == true, "a click that gives the panel the keyboard back also counts")
        try press(125, on: panel) // the row under the keyboard shows its buttons
        let app = try #require(URL(string: "http://acme-web.localhost:8088/"))
        let places: [(CGFloat, CGFloat, MenuCommand)] = [
            (150, 130, .show(project: "sf-acme-web-main")), (334, 130, .run(.down, project: "sf-acme-web-main")), (302, 130, .visit(app)),
            (300, 210, .show(project: "sf-acme-web-fix-login")), (150, 404, .fold(repo: "/src/acme-api")), (336, 24, .settings), (100, 575, .quit),
        ]
        for (x, y, command) in places {
            log.commands = []
            try await Task.sleep(nanoseconds: 50_000_000) // the click before this one ends
            for type in [NSEvent.EventType.leftMouseDown, .leftMouseUp] {
                panel.sendEvent(try #require(NSEvent.mouseEvent(with: type, location: NSPoint(x: x, y: panel.frame.height - y), modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                                                                windowNumber: panel.windowNumber, context: nil, eventNumber: 0, clickCount: 1, pressure: 1)))
            }
            _ = await eventually(timeout: 5) { !log.commands.isEmpty }
            #expect(log.commands == [command])
        }
    }

    @Test func theKeyboardStaysOnTheRowThatChanges() throws {
        let panel = panel()
        for _ in 0..<2 { try press(125, on: panel) }
        for _ in 0..<2 { try press(124, on: panel) }
        let project = "sf-acme-web-feature-checkout-with-a-very-long-branch-name"
        #expect(panel.cursor == .init(line: .row(project), button: .run(.down, project: project), byKeyboard: true))
        panel.model = Example.model { $0.pending = [project: .down] }
        #expect(panel.cursor == .init(line: .row(project), byKeyboard: true), "Stop is on its way")
        panel.model = Example.model { $0.dashboard = .stopped(reason: "x") }
        #expect(panel.cursor == nil)
    }

    @Test func nothingStaysAliveWhileItIsClosed() async {
        let panel = QuietPanel(model: Example.model()) { _ in }
        panel.place(under: icon, in: area)
        #expect(panel.contentView != nil)
        panel.orderOut(nil)
        #expect(await eventually(timeout: 5) { panel.contentView == nil })
        panel.place(under: icon, in: area)
        #expect(panel.contentView != nil && panel.frame.height == 596)
    }

    /// The menus of the system hang from their buttons.
    @Test func theMenusHaveAPlace() throws {
        let panel = panel()
        for _ in 0..<5 { try press(125, on: panel) }
        panel.contentView?.layoutSubtreeIfNeeded()
        func places(_ view: NSView) -> [MenuCommand] { ((view as? MenuAnchor.Place)?.command).map { [$0] } ?? view.subviews.flatMap(places) }
        let found = try #require(panel.contentView.map(places))
        #expect(found.contains(.settings) && found.contains(.more(project: "sf-acme-web-spike-search")))
        let menu = CommandMenu { [log] in log.commands.append($0) }
        menu.add("Stop", .quit)
        menu.add("Not now", nil)
        #expect(menu.items.map(\.isEnabled) == [true, false])
        menu.performActionForItem(at: 0)
        #expect(log.commands == [.quit])
    }
}

@Suite struct SwatchTests {
    /// The colours of tokens.css for one theme, as RRGGBBAA.
    private func tokens(after start: String) throws -> [String: UInt32] {
        let css = try String(contentsOf: Example.repository.appendingPathComponent("internal/dashboard/static/tokens.css"), encoding: .utf8)
        let from = try #require(css.range(of: start)), to = try #require(css.range(of: "\n}", range: from.upperBound..<css.endIndex))
        var found: [String: UInt32] = [:]
        for match in css[from.upperBound..<to.lowerBound].matches(of: /--([a-z0-9-]+):#([0-9A-Fa-f]{6})([0-9A-Fa-f]{2})?;/) {
            found[String(match.1)] = UInt32(match.2 + (match.3 ?? "FF"), radix: 16)
        }
        return found
    }

    @Test func theColoursAreTheOnesOfThePage() throws {
        let dark = try tokens(after: #":root, [data-theme="dark"] {"#), light = try tokens(after: #":root[data-theme="light"] {"#)
        for swatch in Swatch.allCases {
            #expect(dark[swatch.rawValue] == swatch.values.dark, "\(swatch.rawValue), dark")
            #expect(light[swatch.rawValue] == swatch.values.light, "\(swatch.rawValue), light")
        }
    }

    /// The shape of a state without its word, on a row under the pointer.
    @Test func aStateWithoutItsWordCanBeSeen() {
        func light(_ value: UInt32, over back: UInt32 = 0) -> Double {
            let alpha = Double(value & 0xFF) / 255
            func part(_ shift: UInt32) -> Double {
                let c = (Double(value >> shift & 0xFF) * alpha + Double(back >> shift & 0xFF) * (1 - alpha)) / 255
                return c <= 0.03928 ? c / 12.92 : pow((c + 0.055) / 1.055, 2.4)
            }
            return 0.2126 * part(24) + 0.7152 * part(16) + 0.0722 * part(8)
        }
        for theme in [\(dark: UInt32, light: UInt32).dark, \.light] {
            let row = light(Swatch.hover.values[keyPath: theme], over: Swatch.overlay.values[keyPath: theme])
            for swatch in [Swatch.ok, .busy, .attention, .failed, .fgSubtle, .fgMuted] {
                let shape = light(swatch.values[keyPath: theme])
                #expect((max(row, shape) + 0.05) / (min(row, shape) + 0.05) >= 3, "\(swatch)")
            }
        }
    }

    @Test func eachBranchHasItsColour() {
        #expect((0...5).map(Swatch.lane) == [.branchMain, .branch1, .branch2, .branch3, .branch4, .branchMain])
    }
}
