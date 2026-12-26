import SwiftUI

/// The colours of the dashboard that the menu uses, in both themes. The names
/// and the values are the ones of tokens.css, and a test compares them.
enum Swatch: String, CaseIterable {
    case overlay, raised, hover, line, fg, focus, ok, busy, attention, failed
    case lineStrong = "line-strong", lineControl = "line-control"
    case fgMuted = "fg-muted", fgSubtle = "fg-subtle"
    case attentionBack = "attention-bg", failedBack = "failed-bg"
    case dotOK = "dot-ok", dotAttention = "dot-attention", dotFailed = "dot-failed", dotBusy = "dot-busy", dotOff = "dot-off"
    case branchMain = "branch-main", branch1 = "branch-1", branch2 = "branch-2", branch3 = "branch-3", branch4 = "branch-4"

    /// Red, green, blue and alpha, eight bits each.
    var values: (dark: UInt32, light: UInt32) {
        switch self {
        case .overlay: (0x232733FF, 0xFFFFFFFF)
        case .raised: (0x1A1D26FF, 0xFFFFFFFF)
        case .hover: (0xFFFFFF0A, 0x15171E0A)
        case .line: (0x252935FF, 0xE3E5ECFF)
        case .lineStrong: (0x363C4DFF, 0xCDD1DCFF)
        case .lineControl: (0x626A82FF, 0x8B91A3FF)
        case .fg: (0xF1F0ECFF, 0x15171EFF)
        case .fgMuted: (0xA8ADBCFF, 0x535A6BFF)
        case .fgSubtle: (0x8E94A6FF, 0x5F6678FF)
        case .focus: (0xAEA2FFFF, 0x4B36F0FF)
        case .ok: (0x3CC48AFF, 0x12734AFF)
        case .busy: (0x5CC6EAFF, 0x0A6680FF)
        case .attention: (0xF0BF4AFF, 0x855800FF)
        case .failed: (0xFF7D74FF, 0xB4232AFF)
        case .attentionBack: (0xF0BF4A1F, 0x8558001A)
        case .failedBack: (0xFF7D741C, 0xB4232A12)
        case .dotOK: (0x3CC48AFF, 0x1E9E6AFF)
        case .dotAttention: (0xF0BF4AFF, 0xD99A00FF)
        case .dotFailed: (0xFF7D74FF, 0xDC3B36FF)
        case .dotBusy: (0x5CC6EAFF, 0x1195BDFF)
        case .dotOff: (0x6B7386FF, 0x9AA1B2FF)
        case .branchMain: (0x6B7386FF, 0x8B91A3FF)
        case .branch1: (0x4C8DF6FF, 0x2563EBFF)
        case .branch2: (0xE0569BFF, 0xDB2777FF)
        case .branch3: (0xD9772BFF, 0xD9660FFF)
        case .branch4: (0x8F7BF0FF, 0x7356E8FF)
        }
    }

    /// Follows the theme of the view that draws it.
    var nsColor: NSColor {
        let (dark, light) = values
        return NSColor(name: nil) { appearance in
            let v = appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua ? dark : light
            func part(_ shift: UInt32) -> CGFloat { CGFloat(v >> shift & 0xFF) / 255 }
            return NSColor(srgbRed: part(24), green: part(16), blue: part(8), alpha: part(0))
        }
    }

    var color: Color { Color(nsColor: nsColor) }

    /// The colour of a branch, by the number that the dashboard gave it. The trunk is 0.
    static func lane(_ number: Int) -> Swatch {
        let lanes: [Swatch] = [.branchMain, .branch1, .branch2, .branch3, .branch4]
        return lanes.indices.contains(number) ? lanes[number] : .branchMain
    }
}

/// Geist, the typeface of the dashboard. The bundle has its two files. Without
/// them SwiftUI falls back to the system font.
enum Typeface {
    static func register(in folder: URL) {
        let files = (try? FileManager.default.contentsOfDirectory(at: folder, includingPropertiesForKeys: nil)) ?? []
        for file in files where file.pathExtension == "woff2" {
            CTFontManagerRegisterFontsForURL(file as CFURL, .process, nil) // the fallback covers a failure
        }
    }

    static func sans(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font { .custom("Geist", fixedSize: size).weight(weight) }
    static func mono(_ size: CGFloat) -> Font { .custom("Geist Mono", fixedSize: size) }
}
