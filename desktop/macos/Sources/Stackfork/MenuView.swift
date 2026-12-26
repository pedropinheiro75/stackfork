import SwiftUI

/// Draws a `MenuModel`. It is a function of its values: `MenuPanel` has the
/// window, the pointer and the keyboard.
struct MenuView: View {
    static let width: CGFloat = 360

    let model: MenuModel
    var cursor: MenuModel.Cursor?
    /// The height that the tree can have before it scrolls.
    var room = CGFloat.infinity
    var act: (MenuCommand) -> Void = { _ in }
    /// The pointer enters or leaves a place.
    var hover: (MenuModel.Cursor, Bool) -> Void = { _, _ in }

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: 12, style: .continuous)
        VStack(spacing: 0) {
            head
            if let notice = model.notice { NoticeView(notice: notice, buttons: buttons(notice.buttons, .notice)) }
            if let engine = model.engine { strip(engine) }
            if !model.trees.isEmpty { trees }
            foot
        }
        .frame(width: Self.width)
        .background(Swatch.overlay.color)
        .clipShape(shape)
        .overlay(shape.strokeBorder(Swatch.lineStrong.color))
        .focusEffectDisabled()
    }

    private func on(_ line: MenuModel.Line) -> MenuModel.Cursor? { cursor?.line == line ? cursor : nil }

    private func buttons(_ buttons: [MenuModel.Button], _ line: MenuModel.Line) -> Buttons {
        Buttons(buttons: buttons, line: line, cursor: on(line), act: act, hover: hover)
    }

    private var head: some View {
        HStack(spacing: 9) {
            Mark().frame(width: 20, height: 20)
            Text("stackfork").font(Typeface.sans(13, .semibold)).foregroundStyle(Swatch.fg.color)
            Spacer(minLength: 0)
            StatusView(status: model.status)
            buttons([MenuModel.settings], .head)
        }
        .padding(.leading, 14)
        .padding(.trailing, 10)
        .frame(height: 48)
    }

    private func strip(_ engine: MenuModel.Engine) -> some View {
        HStack {
            Text(engine.docker)
            Spacer()
            Text(engine.proxy)
        }
        .font(Typeface.sans(12))
        .foregroundStyle(Swatch.fgMuted.color)
        .lineLimit(1)
        .padding(.horizontal, 14)
        .frame(height: 30)
        .background(Swatch.raised.color)
        .overlay(alignment: .top) { Hairline() }
        .overlay(alignment: .bottom) { Hairline() }
    }

    // MARK: The tree. Every line has a fixed height, so the window knows its size.

    static func height(of trees: [MenuModel.Tree]) -> CGFloat {
        trees.reduce(14 + 4 * CGFloat(max(0, trees.count - 1))) { sum, tree in
            sum + 30 + (tree.rows + (tree.isUnfolded ? tree.folded : [])).reduce(tree.folded.isEmpty ? 0 : 32) { $0 + BranchRow.height($1) }
        }
    }

    private var trees: some View {
        ScrollViewReader { scroll in
            ScrollView {
                VStack(spacing: 4) { ForEach(model.trees, id: \.path) { tree($0) } }
                    .padding(EdgeInsets(top: 6, leading: 8, bottom: 8, trailing: 8))
            }
            .onChange(of: cursor) { if let cursor, cursor.byKeyboard { scroll.scrollTo(cursor.line) } }
        }
        .frame(height: min(room, Self.height(of: model.trees)))
    }

    private func tree(_ tree: MenuModel.Tree) -> some View {
        let more = tree.isUnfolded ? tree.folded : []
        return VStack(spacing: 0) {
            HStack(spacing: 9) {
                StackGlyph()
                Text(tree.name).font(Typeface.sans(13, .semibold)).foregroundStyle(Swatch.fg.color).lineLimit(1)
                Text(tree.summary).font(Typeface.sans(12)).foregroundStyle(Swatch.fgSubtle.color).lineLimit(1)
                Spacer(minLength: 0)
            }
            .padding(.leading, 3)
            .padding(.trailing, 8)
            .frame(height: 30)
            .help(tree.path)
            .accessibilityElement(children: .combine)
            .accessibilityAddTraits(.isHeader)
            ForEach(tree.rows, id: \.project) { row($0, last: tree.folded.isEmpty && $0 == tree.rows.last) }
            if !tree.folded.isEmpty {
                FoldLine(tree: tree, cursor: on(.fold(tree.path)), act: act)
                    .onHover { hover(MenuModel.Cursor(line: .fold(tree.path)), $0) }
                    .id(MenuModel.Line.fold(tree.path))
            }
            ForEach(more, id: \.project) { row($0, last: $0 == more.last) }
        }
    }

    private func row(_ row: MenuModel.Row, last: Bool) -> some View {
        let line = MenuModel.Line.row(row.project)
        return BranchRow(row: row, last: last, cursor: on(line), buttons: buttons(row.buttons, line), act: act)
            .onHover { hover(MenuModel.Cursor(line: line), $0) }
            .id(line)
    }

    private var foot: some View {
        VStack(spacing: 0) {
            ForEach(model.foot, id: \.command) { button in
                FootLine(button: button, cursor: on(.foot(button.command)), act: act)
                    .onHover { hover(MenuModel.Cursor(line: .foot(button.command)), $0) }
            }
        }
        .padding(6)
        .background(Swatch.raised.color)
        .overlay(alignment: .top) { Hairline() }
    }
}

// MARK: Lines

/// One branch: its place in the tree, its name and its state. The line under
/// them says what is wrong. The buttons show while the pointer or the keyboard
/// is on it. When the name needs the space, the word of the state goes away and
/// its shape gets a stronger colour.
private struct BranchRow: View {
    let row: MenuModel.Row
    let last: Bool
    let cursor: MenuModel.Cursor?
    let buttons: Buttons
    let act: (MenuCommand) -> Void

    static func height(_ row: MenuModel.Row) -> CGFloat { row.problem == nil && row.reason == nil ? 32 : 48 }

    var body: some View {
        HStack(alignment: .top, spacing: 4) {
            Fork(row: row, last: last).frame(width: 44)
            VStack(alignment: .leading, spacing: -7) {
                ViewThatFits(in: .horizontal) {
                    line(word: true)
                    line(word: false)
                }
                .frame(height: 32)
                if Self.height(row) > 32 { why.frame(height: 16) }
            }
        }
        .padding(.trailing, 4)
        .frame(height: Self.height(row), alignment: .top)
        .modifier(Target(cursor: cursor))
        .onTapGesture { act(.show(project: row.project)) }
        .help(row.name)
        .contextMenu {
            ForEach(Array(row.actions.enumerated()), id: \.offset) { _, action in
                Button(action.title) { act(action.command) }.disabled(!action.enabled)
            }
            if !row.actions.isEmpty { Divider() }
            Button("Show in the dashboard") { act(.show(project: row.project)) }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(row.spoken)
        .accessibilityAddTraits(.isButton)
        .accessibilityAction { act(.show(project: row.project)) }
        .accessibilityActions {
            ForEach(Array(row.actions.enumerated()), id: \.offset) { _, action in
                if action.enabled { Button(action.title) { act(action.command) } }
            }
        }
    }

    private func line(word: Bool) -> some View {
        HStack(spacing: 4) {
            Text(row.name)
                .font(Typeface.mono(12))
                .foregroundStyle(row.node == "on" || cursor != nil ? Swatch.fg.color : Swatch.fgMuted.color)
                .lineLimit(1)
            Spacer(minLength: 4)
            StatusView(status: row.status, word: word || cursor == nil)
            if cursor != nil, !row.buttons.isEmpty { buttons }
        }
    }

    private var why: some View {
        HStack(spacing: 6) {
            if let problem = row.problem {
                GlyphView(glyph: .slash, color: Swatch.dotFailed.color)
                Text(problem).foregroundStyle(Swatch.failed.color)
            }
            if let reason = row.reason { Text(reason).foregroundStyle(Swatch.fgMuted.color).help(reason) }
        }
        .font(Typeface.sans(12))
        .lineLimit(1)
    }
}

private struct FoldLine: View {
    let tree: MenuModel.Tree
    let cursor: MenuModel.Cursor?
    let act: (MenuCommand) -> Void

    var body: some View {
        HStack(spacing: 4) {
            Fork(row: nil, last: !tree.isUnfolded).frame(width: 44)
            Text("\(tree.folded.count) stopped").font(Typeface.sans(12)).foregroundStyle(Swatch.fgMuted.color).fixedSize()
            Text(tree.folded.map(\.name).joined(separator: ", ")).font(Typeface.mono(11)).foregroundStyle(Swatch.fgSubtle.color).lineLimit(1)
                .padding(.leading, 4)
            Spacer(minLength: 4)
            Image(systemName: tree.isUnfolded ? "chevron.up" : "chevron.down")
                .font(.system(size: 9, weight: .semibold))
                .foregroundStyle(Swatch.fgSubtle.color)
        }
        .padding(.trailing, 12)
        .frame(height: 32)
        .modifier(Target(cursor: cursor))
        .onTapGesture { act(.fold(repo: tree.path)) }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(tree.folded.count) stopped branches of \(tree.name)")
        .accessibilityValue(tree.isUnfolded ? "shown" : "hidden")
        .accessibilityAddTraits(.isButton)
        .accessibilityAction { act(.fold(repo: tree.path)) }
    }
}

private struct FootLine: View {
    let button: MenuModel.Button
    let cursor: MenuModel.Cursor?
    let act: (MenuCommand) -> Void

    var body: some View {
        HStack(spacing: 11) {
            if let icon = button.icon { IconView(icon: icon).foregroundStyle(Swatch.fgMuted.color) }
            Text(button.title).font(Typeface.sans(13)).foregroundStyle(Swatch.fg.color)
            Spacer(minLength: 0)
            if let shortcut = button.shortcut {
                Text(shortcut).font(Typeface.sans(12, .medium)).tracking(3).foregroundStyle(Swatch.fgSubtle.color).accessibilityHidden(true)
            }
        }
        .padding(.leading, 10)
        .padding(.trailing, 9)
        .frame(height: 30)
        .modifier(Target(cursor: cursor))
        .onTapGesture { act(button.command) }
        .accessibilityElement(children: .combine)
        .accessibilityAddTraits(.isButton)
        .accessibilityAction { act(button.command) }
    }
}

private struct NoticeView: View {
    let notice: MenuModel.Notice
    let buttons: Buttons

    var body: some View {
        let failed = notice.tone == .failed
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: failed ? "exclamationmark.circle" : "exclamationmark.triangle")
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(failed ? Swatch.failed.color : Swatch.attention.color)
                .frame(width: 15, height: 18)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text(notice.title).font(Typeface.sans(13, .medium)).foregroundStyle(Swatch.fg.color)
                Text(notice.text).font(Typeface.sans(12)).foregroundStyle(Swatch.fgMuted.color)
                if let detail = notice.detail {
                    Text(detail).font(Typeface.mono(11)).foregroundStyle(Swatch.fgMuted.color).lineLimit(3).padding(.top, 4).help(detail)
                }
                if !notice.buttons.isEmpty { buttons.padding(.top, 8) }
            }
            .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
        }
        .padding(EdgeInsets(top: 12, leading: 14, bottom: 12, trailing: 14))
        .background(failed ? Swatch.failedBack.color : Swatch.attentionBack.color)
        .overlay(alignment: .top) { Hairline() }
    }
}

// MARK: Parts

private struct Hairline: View {
    var body: some View { Swatch.line.color.frame(height: 1) }
}

/// The background of a line under the pointer, and the ring of the keyboard.
private struct Target: ViewModifier {
    let cursor: MenuModel.Cursor?

    func body(content: Content) -> some View {
        content
            .background(cursor == nil ? .clear : Swatch.hover.color, in: RoundedRectangle(cornerRadius: 6))
            .modifier(Ring(shown: cursor?.byKeyboard == true && cursor?.button == nil))
            .contentShape(Rectangle())
    }
}

private struct Ring: ViewModifier {
    let shown: Bool

    func body(content: Content) -> some View {
        content.overlay { if shown { RoundedRectangle(cornerRadius: 6).strokeBorder(Swatch.focus.color, lineWidth: 2) } }
    }
}

/// The buttons of a line. The first one with a word has a border.
private struct Buttons: View {
    let buttons: [MenuModel.Button]
    let line: MenuModel.Line
    let cursor: MenuModel.Cursor?
    let act: (MenuCommand) -> Void
    let hover: (MenuModel.Cursor, Bool) -> Void

    var body: some View {
        HStack(spacing: 4) {
            ForEach(Array(buttons.enumerated()), id: \.offset) { index, button in
                let isOver = cursor?.button == button.command
                Button { act(button.command) } label: {
                    label(button, isFirst: index == 0, isOver: isOver && button.enabled)
                        .modifier(Ring(shown: isOver && cursor?.byKeyboard == true))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .disabled(!button.enabled)
                .opacity(button.enabled ? 1 : 0.45)
                .background(MenuAnchor(command: button.command))
                .onHover { hover(MenuModel.Cursor(line: line, button: button.command), $0) }
                .help(button.help ?? (button.word ? "" : button.title))
                .accessibilityLabel(button.title)
            }
        }
    }

    @ViewBuilder private func label(_ button: MenuModel.Button, isFirst: Bool, isOver: Bool) -> some View {
        let shape = RoundedRectangle(cornerRadius: 6)
        if button.word {
            HStack(spacing: 6) {
                if let icon = button.icon { IconView(icon: icon, size: 14) }
                Text(button.title).font(Typeface.sans(12, .medium)).fixedSize()
            }
            .foregroundStyle(isFirst || isOver ? Swatch.fg.color : Swatch.fgMuted.color)
            .padding(.horizontal, 10)
            .frame(height: 26)
            .background(isOver ? Swatch.hover.color : .clear, in: shape)
            .background(isFirst ? Swatch.raised.color : .clear, in: shape)
            .overlay { if isFirst { shape.strokeBorder(isOver ? Swatch.lineControl.color : Swatch.lineStrong.color) } }
        } else if let icon = button.icon {
            IconView(icon: icon)
                .foregroundStyle(isOver ? Swatch.fg.color : Swatch.fgMuted.color)
                .frame(width: 28, height: 28)
                .background(isOver ? Swatch.hover.color : .clear, in: shape)
        }
    }
}

/// Where a button is, for the menus of the system that hang from it.
struct MenuAnchor: NSViewRepresentable {
    final class Place: NSView { var command: MenuCommand? }

    let command: MenuCommand

    func makeNSView(context: Context) -> Place { Place() }
    func updateNSView(_ view: Place, context: Context) { view.command = command }
}

private struct IconView: View {
    let icon: MenuModel.Icon
    var size: CGFloat = 15

    var body: some View {
        Image(systemName: icon.rawValue).symbolRenderingMode(.monochrome).font(.system(size: size * 0.8, weight: .medium)).frame(width: size, height: size)
    }
}

private struct StatusView: View {
    let status: MenuModel.Status
    var word = true

    var body: some View {
        HStack(spacing: 6) {
            GlyphView(glyph: status.glyph, color: word ? dot.color : alone.color)
            if word { Text(status.text).font(Typeface.sans(13)).foregroundStyle(text.color) }
        }
        .fixedSize()
        .help(status.text)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(status.text)
    }

    /// The dot next to a word is decoration. Alone it needs three to one.
    private var alone: Swatch { status.tone == .ok ? .ok : text }

    private var dot: Swatch {
        switch status.tone {
        case .ok: .dotOK
        case .busy: .dotBusy
        case .attention: .dotAttention
        case .failed: .dotFailed
        case .off: .dotOff
        case .neutral: .fgMuted
        }
    }

    private var text: Swatch {
        switch status.tone {
        case .ok, .neutral: .fgMuted
        case .busy: .busy
        case .attention: .attention
        case .failed: .failed
        case .off: .fgSubtle
        }
    }
}

/// The shapes of a state, in a box of 12 like the ones of the page.
private struct GlyphView: View {
    let glyph: MenuModel.Glyph
    let color: Color

    var body: some View {
        shape.foregroundStyle(color).frame(width: 12, height: 12)
    }

    @ViewBuilder private var shape: some View {
        switch glyph {
        case .dot: Circle().frame(width: 8, height: 8)
        case .ring: Circle().strokeBorder(lineWidth: 1.6).frame(width: 8, height: 8)
        case .half:
            ZStack {
                Circle().strokeBorder(lineWidth: 1.6)
                Circle().trim(from: 0.25, to: 0.75)
            }
            .frame(width: 8, height: 8)
        case .arc: TurningArc()
        case .moon: Image(systemName: "moon").font(.system(size: 9.5, weight: .semibold))
        case .slash: Image(systemName: "nosign").font(.system(size: 9.5, weight: .bold))
        case .ask: Image(systemName: "questionmark").font(.system(size: 9.5, weight: .bold))
        }
    }
}

/// The arc of a state that changes. Core Animation turns it at no cost for the
/// app. A SwiftUI animation takes a whole core, also while the panel is closed.
private struct TurningArc: NSViewRepresentable {
    final class Arc: NSView {
        private let line = CAShapeLayer()

        override init(frame: NSRect) {
            super.init(frame: frame)
            wantsLayer = true
            line.frame = CGRect(x: 0, y: 0, width: 12, height: 12)
            let path = CGMutablePath()
            path.addArc(center: CGPoint(x: 6, y: 6), radius: 3.65, startAngle: .pi / 2, endAngle: -.pi * 0.9, clockwise: true)
            line.path = path
            line.fillColor = nil
            line.lineWidth = 1.7
            line.lineCap = .round
            layer?.addSublayer(line)
        }

        required init?(coder: NSCoder) { nil }

        override var intrinsicContentSize: NSSize { NSSize(width: 12, height: 12) }
        override var wantsUpdateLayer: Bool { true }
        override func updateLayer() { line.strokeColor = Swatch.dotBusy.nsColor.cgColor } // in the theme of the view

        override func viewDidMoveToWindow() {
            guard window != nil, !NSWorkspace.shared.accessibilityDisplayShouldReduceMotion else { return }
            let turn = CABasicAnimation(keyPath: "transform.rotation.z")
            turn.byValue = -2 * Double.pi
            turn.duration = 1.2
            turn.repeatCount = .infinity
            line.add(turn, forKey: "turn")
        }
    }

    func makeNSView(context: Context) -> Arc { Arc() }
    func updateNSView(_ view: Arc, context: Context) {}
}

// MARK: Drawings

/// The line of a branch: it leaves the trunk of its repository and ends in the
/// node. Sleep is a dashed line and a hollow node, and a stopped one is grey.
/// Without a row it is the line of the folded branches.
private struct Fork: View {
    let row: MenuModel.Row?
    let last: Bool

    var body: some View {
        Canvas { context, size in
            let trunk = Swatch.branchMain.color
            func line(_ path: Path, _ color: Color, dash: [CGFloat] = []) {
                context.stroke(path, with: .color(color), style: StrokeStyle(lineWidth: 1.6, lineCap: dash.isEmpty ? .round : .butt, dash: dash))
            }
            func down(_ from: CGFloat, _ to: CGFloat) {
                line(Path { $0.move(to: CGPoint(x: 10, y: from)); $0.addLine(to: CGPoint(x: 10, y: to)) }, trunk)
            }
            func circle(_ x: CGFloat, _ y: CGFloat, _ radius: CGFloat) -> Path {
                Path(ellipseIn: CGRect(x: x - radius, y: y - radius, width: radius * 2, height: radius * 2))
            }
            func node(_ x: CGFloat, _ color: Color, filled: Bool) {
                if filled { context.fill(circle(x, 16, 4.5), with: .color(color)) } else { line(circle(x, 16, 3.7), color) }
            }

            if let row, row.lane == 0 {
                down(0, 11)
                if !last { down(21, size.height) }
                node(10, trunk, filled: row.node == "on")
                return
            }
            if !last { down(0, size.height) }
            let color = row.map { $0.node == "off" ? trunk : Swatch.lane($0.lane).color } ?? trunk
            let curve = Path {
                $0.move(to: CGPoint(x: 10, y: 0))
                $0.addCurve(to: CGPoint(x: row == nil ? 24 : 25, y: 16), control1: CGPoint(x: 10, y: 11), control2: CGPoint(x: 14, y: 16))
            }
            line(curve, color, dash: row?.node == "sleep" ? [2.5, 2.5] : [])
            if let row {
                node(29, color, filled: row.node == "on")
            } else {
                for x in [27.5, 32, 36.5] as [CGFloat] { context.fill(circle(x, 16, 1.3), with: .color(trunk)) }
            }
        }
        .accessibilityHidden(true)
    }
}

/// The stack of a repository, in a box of 16.
struct StackGlyph: View {
    private static let bars: [(rect: CGRect, opacity: CGFloat)] = [
        (CGRect(x: 2, y: 3, width: 12, height: 2.6), 1), (CGRect(x: 3, y: 6.7, width: 10, height: 2.6), 0.8), (CGRect(x: 4, y: 10.4, width: 8, height: 2.6), 0.6),
    ]

    var body: some View {
        Canvas { context, _ in
            for bar in Self.bars { context.fill(Path(roundedRect: bar.rect, cornerRadius: 1.1), with: .color(Swatch.fgMuted.color.opacity(bar.opacity))) }
        }
        .frame(width: 16, height: 16)
        .accessibilityHidden(true)
    }

    /// The icon in the menu bar. A template follows the colours of the bar.
    static func image() -> NSImage {
        let image = NSImage(size: NSSize(width: 18, height: 18), flipped: true) { frame in
            NSAffineTransform(transform: AffineTransform(scale: frame.width / 16)).concat()
            for bar in bars {
                NSColor.black.withAlphaComponent(bar.opacity).setFill()
                NSBezierPath(roundedRect: bar.rect, xRadius: 1.1, yRadius: 1.1).fill()
            }
            return true
        }
        image.isTemplate = true
        return image
    }
}

/// The logo (docs/logo.svg), in a box of 24.
private struct Mark: View {
    var body: some View {
        Canvas { context, size in
            context.scaleBy(x: size.width / 24, y: size.height / 24)
            let bars: [(CGRect, Double)] = [(CGRect(x: 4, y: 1.2, width: 16, height: 2.6), 1), (CGRect(x: 5.4, y: 4.7, width: 13.2, height: 2.6), 0.85),
                                            (CGRect(x: 6.8, y: 8.2, width: 10.4, height: 2.6), 0.7)]
            for (bar, opacity) in bars {
                context.fill(Path(roundedRect: bar, cornerRadius: 1.1), with: .color(Swatch.branchMain.color.opacity(opacity)))
            }
            for (x, swatch) in [(4.6, Swatch.branch1), (12, .branch2), (19.4, .dotOK)] as [(CGFloat, Swatch)] {
                let line = Path {
                    $0.move(to: CGPoint(x: 12, y: 11.4))
                    $0.addCurve(to: CGPoint(x: x, y: 19), control1: CGPoint(x: 12, y: 15.4), control2: CGPoint(x: x, y: 14))
                }
                context.stroke(line, with: .color(swatch.color), style: StrokeStyle(lineWidth: 1.6, lineCap: .round))
                context.fill(Path(ellipseIn: CGRect(x: x - 2.4, y: 18.2, width: 4.8, height: 4.8)), with: .color(swatch.color))
            }
        }
        .accessibilityHidden(true)
    }
}
