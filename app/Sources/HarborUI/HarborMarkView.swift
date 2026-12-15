import AppKit
import HarborKit
import SwiftUI

extension HarborStore.Health {
    /// The badge on Snug Harbor's mark for this state; none when all is well.
    public var markBadge: HarborMark.Badge? {
        switch self {
        case .ok: nil
        case .busy: .busy
        case .attention: .attention
        case .unreachable: .unreachable
        case .offlineSharing: .sharing
        }
    }
}

/// Snug Harbor's mark with the badge for the current health, tinted like a symbol.
public struct HarborMarkView: View {
    var health: HarborStore.Health
    var height: CGFloat

    public init(health: HarborStore.Health, height: CGFloat = 18) {
        self.health = health
        self.height = height
    }

    public var body: some View {
        Image(nsImage: HarborMark.image(badge: health.markBadge, height: height))
            .renderingMode(.template)
    }
}
