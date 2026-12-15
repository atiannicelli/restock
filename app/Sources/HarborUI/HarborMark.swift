import AppKit

/// Snug Harbor's monochrome mark (a wireframe globe on a small desktop computer) as a template image, with an optional
/// status badge in the bottom-right corner. Drawn on a 20×18 pt grid so it sits like other menu bar icons.
public enum HarborMark {
    public enum Badge: Sendable, CaseIterable {
        case busy, attention, unreachable, sharing
    }

    static let grid = CGSize(width: 20, height: 18)
    private static let globe = (center: CGPoint(x: 10, y: 6.2), radius: 4.9)
    private static let badgeCenter = CGPoint(x: 16.5, y: 14.5)
    private static let badgeRadius: CGFloat = 3.5
    private static let tilt = 14 * CGFloat.pi / 180

    /// The mark at `height` points, as a template image that AppKit tints for light and dark backgrounds.
    public static func image(badge: Badge? = nil, height: CGFloat = 18) -> NSImage {
        let scale = height / grid.height
        let image = NSImage(size: NSSize(width: grid.width * scale, height: height), flipped: true) { _ in
            guard let cg = NSGraphicsContext.current?.cgContext else { return false }
            cg.scaleBy(x: scale, y: scale)
            draw(in: cg, badge: badge)
            return true
        }
        image.isTemplate = true
        image.accessibilityDescription = "Snug Harbor"
        return image
    }

    /// Draws into a context whose y axis points down, in grid units.
    static func draw(in cg: CGContext, badge: Badge?) {
        cg.setFillColor(.black)
        cg.setStrokeColor(.black)
        cg.setLineCap(.round)
        cg.setLineJoin(.round)

        cg.saveGState()
        if badge == .unreachable { cg.setAlpha(0.45) }
        cg.beginTransparencyLayer(auxiliaryInfo: nil)
        drawGlobe(in: cg)
        drawComputer(in: cg)
        if badge != nil {
            cg.setBlendMode(.clear)
            cg.fillEllipse(in: circle(badgeCenter, badgeRadius + 1))
        }
        cg.endTransparencyLayer()
        cg.restoreGState()

        guard let badge else { return }
        cg.beginTransparencyLayer(auxiliaryInfo: nil)
        drawBadge(badge, in: cg)
        cg.endTransparencyLayer()
    }

    private static func drawGlobe(in cg: CGContext) {
        cg.setLineWidth(1.2)
        cg.strokeEllipse(in: circle(globe.center, globe.radius))
        cg.setLineWidth(0.85)
        for lon in [-50.0, 0, 50] { graticule(in: cg, steps: 48) { t in (lat: -90 + 180 * t, lon: lon) } }
        for lat in [-40.0, 0, 40] { graticule(in: cg, steps: 72) { t in (lat: lat, lon: -180 + 360 * t) } }
    }

    /// Strokes the visible part of a line of latitude or longitude, seen from slightly above the equator.
    private static func graticule(in cg: CGContext, steps: Int, _ point: (CGFloat) -> (lat: Double, lon: Double)) {
        var drawing = false
        for i in 0...steps {
            let p = point(CGFloat(i) / CGFloat(steps))
            let lat = p.lat * .pi / 180, lon = p.lon * .pi / 180
            let x = cos(lat) * sin(lon)
            let y = cos(tilt) * sin(lat) - sin(tilt) * cos(lat) * cos(lon)
            let z = sin(tilt) * sin(lat) + cos(tilt) * cos(lat) * cos(lon)
            let q = CGPoint(x: globe.center.x + globe.radius * x, y: globe.center.y - globe.radius * y)
            if z < 0 {
                drawing = false
            } else if drawing {
                cg.addLine(to: q)
            } else {
                cg.move(to: q)
                drawing = true
            }
        }
        cg.strokePath()
    }

    private static func drawComputer(in cg: CGContext) {
        cg.setLineWidth(0.5)
        cg.addLines(between: [
            CGPoint(x: 3.6, y: 12.5), CGPoint(x: 16.4, y: 12.5), CGPoint(x: 18.4, y: 14.3), CGPoint(x: 1.6, y: 14.3),
        ])
        cg.closePath()
        cg.drawPath(using: .fillStroke)
        cg.addPath(CGPath(roundedRect: CGRect(x: 1.6, y: 14.95, width: 16.8, height: 2.35), cornerWidth: 0.9, cornerHeight: 0.9, transform: nil))
        cg.fillPath()
        cg.saveGState()
        cg.setBlendMode(.clear)
        cg.fillEllipse(in: circle(CGPoint(x: 15.4, y: 15.9), 0.7))
        cg.restoreGState()
    }

    private static func drawBadge(_ badge: Badge, in cg: CGContext) {
        let c = badgeCenter, r = badgeRadius
        switch badge {
        case .busy:
            // A bold downward arrow.
            cg.fill(CGRect(x: c.x - 0.6, y: c.y - r, width: 1.2, height: r))
            cg.setLineWidth(0.5)
            cg.addLines(between: [CGPoint(x: c.x - 3, y: c.y - 0.4), CGPoint(x: c.x + 3, y: c.y - 0.4), CGPoint(x: c.x, y: c.y + r - 0.25)])
            cg.closePath()
            cg.drawPath(using: .fillStroke)
        case .attention:
            // A rounded warning triangle with an exclamation mark cut out of it.
            cg.setLineWidth(0.9)
            cg.addLines(between: [CGPoint(x: c.x, y: c.y - 3.1), CGPoint(x: c.x + 3.2, y: c.y + 2.9), CGPoint(x: c.x - 3.2, y: c.y + 2.9)])
            cg.closePath()
            cg.drawPath(using: .fillStroke)
            cg.setBlendMode(.clear)
            cg.fill(CGRect(x: c.x - 0.5, y: c.y - 1.3, width: 1, height: 2.4))
            cg.fill(CGRect(x: c.x - 0.5, y: c.y + 1.7, width: 1, height: 1))
        case .unreachable:
            // A ring with a slash through it.
            cg.setLineWidth(1.1)
            cg.strokeEllipse(in: circle(c, r - 0.55))
            let d = (r - 0.55) * 0.7071
            cg.move(to: CGPoint(x: c.x + d, y: c.y - d))
            cg.addLine(to: CGPoint(x: c.x - d, y: c.y + d))
            cg.strokePath()
        case .sharing:
            // A dot with two broadcast arcs above it.
            let origin = CGPoint(x: c.x, y: c.y + 2.6)
            cg.fillEllipse(in: circle(origin, 0.95))
            cg.setLineWidth(1.1)
            for radius in [2.6, 4.7] as [CGFloat] {
                cg.addArc(center: origin, radius: radius, startAngle: -.pi * 3 / 4, endAngle: -.pi / 4, clockwise: false)
                cg.strokePath()
            }
        }
    }

    private static func circle(_ center: CGPoint, _ radius: CGFloat) -> CGRect {
        CGRect(x: center.x - radius, y: center.y - radius, width: radius * 2, height: radius * 2)
    }
}
