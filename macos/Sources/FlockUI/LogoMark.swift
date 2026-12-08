import AppKit
import SwiftUI

/// Flock's logomark, from the template images that build-app.sh puts in the app bundle
/// (rendered by design/icongen), always the whole mark. A dot at its lower right says what isn't
/// as usual: ember for what needs attention, grey while Flock is stopped, red when it should run
/// and doesn't. Without the bundle (`swift run`), an SF Symbol bird.
struct LogoMark: View {
    enum Mode {
        /// Running; needs attention; stopped by the user; not answering.
        case running, warning, off, down

        var dot: Color? {
            switch self {
            case .running: nil
            case .warning: .flockEmber
            case .off: Color(nsColor: .systemGray)
            case .down: Color(nsColor: .systemRed)
            }
        }

        var fallback: String {
            switch self {
            case .running, .warning: "bird.fill"
            case .off, .down: "bird"
            }
        }
    }

    /// Where the dot is in the mark's square, as fractions of its side (from the top left): its
    /// center, its radius, and the radius of the gap that keeps it apart from the mark.
    private static let dotCenter = 0.76, dotRadius = 0.2, gapRadius = 0.27

    var mode: Mode = .running
    /// Points; nil is the menu bar's 18-point image.
    var size: CGFloat? = nil

    var body: some View {
        if let size, let image = Self.image("LogoMark") {
            Image(nsImage: image).resizable().frame(width: size, height: size)
                .mask { Self.gap(size, cut: mode.dot != nil) }
                .overlay {
                    if let dot = mode.dot {
                        Circle().fill(dot)
                            .frame(width: size * Self.dotRadius * 2, height: size * Self.dotRadius * 2)
                            .position(x: size * Self.dotCenter, y: size * Self.dotCenter)
                    }
                }
        } else if size == nil, let image = Self.menuBarImage(mode) {
            Image(nsImage: image)
        } else {
            Image(systemName: mode.fallback)
                .font(size.map { .system(size: $0 * 0.8) } ?? .body)
        }
    }

    /// Everything but a circle around the dot.
    private static func gap(_ size: CGFloat, cut: Bool) -> some View {
        Canvas { context, canvas in
            context.fill(Path(CGRect(origin: .zero, size: canvas)), with: .color(.black))
            if cut {
                context.blendMode = .destinationOut
                let r = size * gapRadius
                context.fill(Path(ellipseIn: CGRect(x: size * dotCenter - r, y: size * dotCenter - r, width: r * 2, height: r * 2)), with: .color(.black))
            }
        }
    }

    @MainActor private static var cache: [String: NSImage] = [:]

    @MainActor private static func image(_ resource: String) -> NSImage? {
        if let image = cache[resource] {
            return image
        }
        guard let image = Bundle.main.image(forResource: resource) else {
            return nil
        }
        image.isTemplate = true
        cache[resource] = image
        return image
    }

    /// The menu bar's image. macOS colors a template image for the menu bar, all of it in one color,
    /// so a mark with a dot draws itself: the mark in the menu bar's color (decided each time it is
    /// drawn, from the appearance it is drawn for) and the dot in its own.
    @MainActor private static func menuBarImage(_ mode: Mode) -> NSImage? {
        guard let mark = image("MenuBar") else {
            return nil
        }
        guard let dot = mode.dot else {
            return mark
        }
        let key = "MenuBar.\(mode)"
        if let image = cache[key] {
            return image
        }
        let color = NSColor(dot)
        let image = NSImage(size: mark.size, flipped: false) { rect in
            let dark = NSAppearance.currentDrawing().bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            (dark ? NSColor.white : NSColor.black).setFill()
            rect.fill()
            mark.draw(in: rect, from: .zero, operation: .destinationIn, fraction: 1)

            // The image's origin is at the bottom left.
            let side = rect.width
            let center = CGPoint(x: side * dotCenter, y: side * (1 - dotCenter))
            func circle(_ radius: CGFloat) -> NSBezierPath {
                NSBezierPath(ovalIn: NSRect(x: center.x - radius, y: center.y - radius, width: radius * 2, height: radius * 2))
            }
            NSGraphicsContext.current?.compositingOperation = .clear
            circle(side * gapRadius).fill()
            NSGraphicsContext.current?.compositingOperation = .sourceOver
            color.setFill()
            circle(side * dotRadius).fill()
            return true
        }
        cache[key] = image
        return image
    }
}

extension Color {
    /// The brand's logomark color: teal on light backgrounds, mint on dark (as the Windows app's
    /// notification area icon).
    static let flockMark = Color(nsColor: NSColor(name: nil) { appearance in
        appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            ? NSColor(srgbRed: 0xEF / 255, green: 0xFC / 255, blue: 0xFD / 255, alpha: 1)
            : NSColor(srgbRed: 0x0D / 255, green: 0x7A / 255, blue: 0x8C / 255, alpha: 1)
    })

    /// Ember, the brand's color for what needs attention now.
    static let flockEmber = Color(.sRGB, red: 0xE8 / 255, green: 0x79 / 255, blue: 0x2B / 255)
}

/// The app icon, as Finder shows it (the tile is 80% of it: Apple's icon grid leaves room for the shadow).
struct AppIconView: View {
    var size: CGFloat

    var body: some View {
        Image(nsImage: NSApp.applicationIconImage)
            .resizable()
            .frame(width: size, height: size)
    }
}
