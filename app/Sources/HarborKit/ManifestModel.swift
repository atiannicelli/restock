import Foundation
import Observation
import HarborAPI

/// The manifest browser: categories, items, variants, loadouts, and the items picked for the next stow plan.
@MainActor
@Observable
public final class ManifestModel {
    /// An item the user picked, waiting to go into a stow plan.
    public struct Pick: Identifiable, Equatable, Sendable {
        public var id: String { supplyId }
        public var supplyId: String
        public var title: String
        public var variant: String
        public var region: Schemas.Region?

        public init(supplyId: String, title: String, variant: String, region: Schemas.Region? = nil) {
            self.supplyId = supplyId
            self.title = title
            self.variant = variant
            self.region = region
        }
    }

    public let store: HarborStore
    public private(set) var categories: [Schemas.CategoryInfo] = []
    public private(set) var supplies: [Schemas.SupplySummary] = []
    public private(set) var loadouts: [Schemas.Loadout] = []
    public private(set) var isLoading = false
    public private(set) var loadError: String?
    @ObservationIgnored private var loadedRevision: Int?

    /// `nil` shows every category.
    public var category: Schemas.CatalogCategory?
    public var search = ""
    /// Show items that belong to a later phase.
    public var showUnavailable = false
    public private(set) var picks: [Pick] = []
    /// The drive new items go to; `nil` lets harbord choose the primary drive.
    public var targetDockId: String?

    public init(store: HarborStore) {
        self.store = store
    }

    public func load(force: Bool = false) async {
        guard force || loadedRevision != store.manifestRevision else { return }
        isLoading = true
        defer { isLoading = false }
        let api = store.api
        do {
            async let categories = APIError.unwrap(api.listCategories()) { try $0.ok.body.json.categories }
            async let supplies = APIError.unwrap(api.listSupplies()) { try $0.ok.body.json.items }
            async let loadouts = APIError.unwrap(api.listLoadouts()) { try $0.ok.body.json.loadouts }
            self.categories = try await categories
            self.supplies = try await supplies
            self.loadouts = try await loadouts
            loadError = nil
            loadedRevision = store.manifestRevision
        } catch {
            loadError = HarborStore.describe(error)
        }
    }

    public var filteredSupplies: [Schemas.SupplySummary] {
        let terms = search.lowercased().split(separator: " ").map(String.init)
        return supplies.filter { item in
            if item.hidden { return false }
            if let category, item.category != category { return false }
            if !showUnavailable && !item.status.available && item.status.unavailableReason == .laterPhase { return false }
            guard !terms.isEmpty else { return true }
            let haystack = ([item.title, item.summary, item.publisher ?? ""] + (item.tags ?? [])).joined(separator: " ").lowercased()
            return terms.allSatisfy(haystack.contains)
        }
    }

    public func supplies(in category: Schemas.CatalogCategory) -> [Schemas.SupplySummary] {
        filteredSupplies.filter { $0.category == category }
    }

    public func supply(id: String) -> Schemas.SupplySummary? {
        supplies.first { $0.id == id }
    }

    public func isStowed(_ item: Schemas.SupplySummary) -> Bool {
        !item.status.storeIds.isEmpty
    }

    /// Items with parameters need a region before they can be planned.
    public func needsRegion(_ item: Schemas.SupplySummary) -> Bool {
        item.hasParams
    }

    public func defaultVariant(_ item: Schemas.SupplySummary) -> Schemas.SupplySummary.VariantsPayloadPayload? {
        item.variants.first { $0.id == item.defaultVariant } ?? item.variants.first
    }

    // MARK: Picks

    public func pick(_ item: Schemas.SupplySummary, variant: String? = nil, region: Schemas.Region? = nil) {
        let pick = Pick(supplyId: item.id, title: item.title, variant: variant ?? item.defaultVariant, region: region)
        if let index = picks.firstIndex(where: { $0.supplyId == item.id }) {
            picks[index] = pick
        } else {
            picks.append(pick)
        }
    }

    public func unpick(_ supplyId: String) {
        picks.removeAll { $0.supplyId == supplyId }
    }

    public func isPicked(_ supplyId: String) -> Bool {
        picks.contains { $0.supplyId == supplyId }
    }

    public func clearPicks() {
        picks.removeAll()
    }

    /// The manifest sizes of the picks; the stow plan replaces these with resolved sizes.
    public var approxPickedBytes: Int64 {
        picks.reduce(0) { total, pick in
            let variant = supply(id: pick.supplyId)?.variants.first { $0.id == pick.variant }
            return total + (variant?.approxBytes ?? 0)
        }
    }

    public func stowPlanRequest() -> Schemas.StowPlanRequest {
        let changes = picks.map { pick in
            Schemas.StowPlanChange.add(.init(
                op: .add,
                supplyId: pick.supplyId,
                variant: pick.variant,
                params: pick.region.map { Schemas.Params(region: $0) },
                dockId: targetDockId
            ))
        }
        return .init(changes: changes)
    }

    public static func loadoutRequest(_ loadout: Schemas.Loadout, region: Schemas.Region?, dockId: String?) -> Schemas.StowPlanRequest {
        .init(loadout: .init(id: loadout.id, dockId: dockId, params: region.map { Schemas.Params(region: $0) }))
    }

    public static func removalRequest(_ entries: [Schemas.StoreEntry]) -> Schemas.StowPlanRequest {
        .init(changes: entries.map { .remove(.init(op: .remove, storeId: $0.id)) })
    }

    public static func moveRequest(_ entry: Schemas.StoreEntry, to dockId: String) -> Schemas.StowPlanRequest {
        .init(changes: [.move(.init(op: .move, storeId: entry.id, dockId: dockId))])
    }

    public static func variantRequest(_ entry: Schemas.StoreEntry, variant: String) -> Schemas.StowPlanRequest {
        .init(changes: [.change(.init(op: .change, storeId: entry.id, variant: variant))])
    }

    // MARK: Regions

    public func searchRegions(_ query: String) async -> [Schemas.RegionEntry] {
        let query = query.trimmingCharacters(in: .whitespaces)
        guard !query.isEmpty else { return [] }
        return (try? await APIError.unwrap(store.api.listRegions(query: .init(q: query, limit: 20))) {
            try $0.ok.body.json.regions
        }) ?? []
    }

    public static func region(_ entry: Schemas.RegionEntry) -> Schemas.Region {
        .init(id: entry.id, name: entry.parentName.map { "\(entry.name), \($0)" } ?? entry.name, bbox: entry.bbox)
    }

    public static func loadoutNeedsRegion(_ loadout: Schemas.Loadout) -> Bool {
        loadout.needsParams?.contains("region") ?? false
    }
}
