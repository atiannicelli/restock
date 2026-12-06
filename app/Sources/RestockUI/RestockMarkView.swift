import AppKit
import RestockKit
import SwiftUI

extension RestockStore.Health {
    /// The badge on Restock's mark for this state; none when all is well.
    public var markBadge: RestockMark.Badge? {
        switch self {
        case .ok: nil
        case .busy: .busy
        case .attention: .attention
        case .unreachable: .unreachable
        case .offlineSharing: .sharing
        }
    }
}

/// Restock's mark with the badge for the current health, tinted like a symbol.
public struct RestockMarkView: View {
    var health: RestockStore.Health
    var height: CGFloat

    public init(health: RestockStore.Health, height: CGFloat = 18) {
        self.health = health
        self.height = height
    }

    public var body: some View {
        Image(nsImage: RestockMark.image(badge: health.markBadge, height: height))
            .renderingMode(.template)
    }
}
