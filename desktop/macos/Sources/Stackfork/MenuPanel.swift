import AppKit
import Carbon.HIToolbox
import SwiftUI

extension MenuKey {
    init?(_ event: NSEvent) {
        let modifiers = event.modifierFlags.intersection([.command, .option, .control])
        if modifiers == .command {
            switch event.charactersIgnoringModifiers {
            case "q": self = .quit
            case "w", ".": self = .escape
            default: return nil
            }
            return
        }
        guard modifiers.isEmpty else { return nil }
        switch Int(event.keyCode) {
        case kVK_UpArrow: self = .up
        case kVK_DownArrow: self = .down
        case kVK_Tab: self = event.modifierFlags.contains(.shift) ? .up : .down
        case kVK_LeftArrow: self = .left
        case kVK_RightArrow: self = .right
        case kVK_Return, kVK_ANSI_KeypadEnter, kVK_Space: self = .enter
        case kVK_Escape: self = .escape
        default: return nil
        }
    }
}

/// Every click counts, also one that gives the panel the keyboard back.
private final class MenuHost: NSHostingView<MenuView> {
    override func acceptsFirstMouse(for event: NSEvent?) -> Bool { true }
}

/// The panel under the icon. It is a window and not an `NSMenu`, because a menu
/// cannot draw the lines of the tree nor have buttons in a row. It takes the
/// keyboard while the app of the person stays in front.
@MainActor
class MenuPanel: NSPanel {
    var model: MenuModel {
        didSet { if model != oldValue { cursor = model.settled(cursor); fit() } }
    }
    private(set) var cursor: MenuModel.Cursor?

    private let act: (MenuCommand) -> Void
    private var host: MenuHost?
    /// Where the icon is, and the part of its screen that a window can cover.
    private var icon = NSRect.zero, area = NSRect.zero
    /// The height that the tree can have before it scrolls.
    private var room = CGFloat.infinity
    /// Where the pointer was at the last key. A row that scrolls under a pointer
    /// at rest does not take the place of the keyboard.
    private var restingPointer: NSPoint?

    init(model: MenuModel, act: @escaping (MenuCommand) -> Void) {
        self.model = model
        self.act = act
        super.init(contentRect: NSRect(x: 0, y: 0, width: MenuView.width, height: 100), styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: true)
        isOpaque = false
        backgroundColor = .clear
        hasShadow = true
        level = .popUpMenu
        collectionBehavior = [.moveToActiveSpace, .fullScreenAuxiliary, .transient, .ignoresCycle]
        hidesOnDeactivate = false // the app is never the active one while the panel shows
        isReleasedWhenClosed = false
        allowsToolTipsWhenApplicationIsInactive = true
        setAccessibilityLabel("Stackfork")
    }

    /// Puts the panel under the icon. Its views are new, so that it opens at the
    /// top of the tree and knows nothing of where the pointer was the last time.
    func place(under icon: NSRect, in area: NSRect) {
        self.icon = icon
        self.area = area
        cursor = nil
        let host = MenuHost(rootView: view())
        host.sizingOptions = [.intrinsicContentSize]
        self.host = host
        contentView = host
        fit()
    }

    // MARK: Size and place

    static let margin: CGFloat = 8

    /// The panel hangs from the icon, centred on it and inside the screen.
    static func frame(height: CGFloat, under icon: NSRect, in area: NSRect) -> NSRect {
        let x = min(max(icon.midX - MenuView.width / 2, area.minX + margin), area.maxX - MenuView.width - margin)
        return NSRect(x: x.rounded(), y: min(icon.minY, area.maxY) - margin - height, width: MenuView.width, height: height)
    }

    /// Gives the panel the height of what it shows. A tree that is too long for
    /// the screen scrolls.
    private func fit() {
        guard let host else { return }
        func height(_ room: CGFloat) -> CGFloat {
            self.room = room
            host.rootView = view()
            return host.fittingSize.height
        }
        var frame = Self.frame(height: height(.infinity), under: icon, in: area)
        let over = area.minY + Self.margin - frame.minY
        if over > 0 { frame = Self.frame(height: height(max(80, MenuView.height(of: model.trees) - over)), under: icon, in: area) }
        setFrame(frame, display: true)
        invalidateShadow()
    }

    private func view() -> MenuView {
        MenuView(model: model, cursor: cursor, room: room, act: act, hover: { [weak self] in self?.hover($0, $1) })
    }

    /// Opens a menu of the system under the button of a command.
    func popUp(_ menu: NSMenu, under command: MenuCommand) {
        func find(_ view: NSView) -> NSView? {
            if (view as? MenuAnchor.Place)?.command == command { return view }
            return view.subviews.lazy.compactMap(find).first
        }
        guard let host, let button = find(host) else { return }
        let frame = convertToScreen(button.convert(button.bounds, to: nil))
        menu.popUp(positioning: nil, at: NSPoint(x: frame.maxX - menu.size.width, y: frame.minY - 4), in: nil)
    }

    override func orderOut(_ sender: Any?) {
        super.orderOut(sender)
        // nothing stays alive while the menu is closed. Later, because a click in
        // one of these views can be what closes it.
        DispatchQueue.main.async { [weak self] in
            guard let self, !self.isVisible else { return }
            self.host = nil
            self.contentView = nil
        }
    }

    // MARK: The pointer and the keyboard

    private func hover(_ place: MenuModel.Cursor, _ isOver: Bool) {
        let pointer = NSEvent.mouseLocation
        guard pointer != restingPointer else { return }
        restingPointer = nil
        move(to: model.cursor(from: cursor, pointer: place, isOver: isOver))
    }

    private func move(to next: MenuModel.Cursor?) {
        guard next != cursor else { return }
        cursor = next
        host?.rootView = view()
    }

    override var canBecomeKey: Bool { true }

    override func performKeyEquivalent(with event: NSEvent) -> Bool { press(event) || super.performKeyEquivalent(with: event) }

    override func sendEvent(_ event: NSEvent) {
        if event.type == .keyDown, press(event) { return }
        super.sendEvent(event)
    }

    private func press(_ event: NSEvent) -> Bool {
        guard let key = MenuKey(event) else { return false }
        restingPointer = NSEvent.mouseLocation
        // a key that stays down moves, but it does a thing only once
        if event.isARepeat, key == .enter || key == .quit { return true }
        switch key {
        case .escape: act(.close)
        case .quit: act(.quit)
        case .enter: if let cursor, let command = model.command(at: cursor) { act(command) }
        case .up, .down, .left, .right:
            move(to: model.cursor(after: key, from: cursor))
            if let cursor, NSWorkspace.shared.isVoiceOverEnabled { AccessibilityNotification.Announcement(model.spoken(at: cursor)).post() }
        }
        return true
    }
}
