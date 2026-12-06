import Foundation
import Observation
import RestockAPI

/// The catalog browser: categories, items, variants, starter kits, and the items picked for the next plan.
@MainActor
@Observable
public final class CatalogModel {
    /// An item the user picked, waiting to go into a storage plan.
    public struct Pick: Identifiable, Equatable, Sendable {
        public var id: String { itemId }
        public var itemId: String
        public var title: String
        public var variant: String
        public var region: Schemas.Region?

        public init(itemId: String, title: String, variant: String, region: Schemas.Region? = nil) {
            self.itemId = itemId
            self.title = title
            self.variant = variant
            self.region = region
        }
    }

    public let store: RestockStore
    public private(set) var categories: [Schemas.CategoryInfo] = []
    public private(set) var items: [Schemas.CatalogItemSummary] = []
    public private(set) var kits: [Schemas.Kit] = []
    public private(set) var isLoading = false
    public private(set) var loadError: String?
    @ObservationIgnored private var loadedRevision: Int?

    /// `nil` shows every category.
    public var category: Schemas.CatalogCategory?
    public var search = ""
    /// Show items that belong to a later phase.
    public var showUnavailable = false
    public private(set) var picks: [Pick] = []
    /// The drive new items go to; `nil` lets restockd choose the primary drive.
    public var targetVolumeId: String?

    public init(store: RestockStore) {
        self.store = store
    }

    public func load(force: Bool = false) async {
        guard force || loadedRevision != store.catalogRevision else { return }
        isLoading = true
        defer { isLoading = false }
        let api = store.api
        do {
            async let categories = APIError.unwrap(api.listCategories()) { try $0.ok.body.json.categories }
            async let items = APIError.unwrap(api.listCatalogItems()) { try $0.ok.body.json.items }
            async let kits = APIError.unwrap(api.listKits()) { try $0.ok.body.json.kits }
            self.categories = try await categories
            self.items = try await items
            self.kits = try await kits
            loadError = nil
            loadedRevision = store.catalogRevision
        } catch {
            loadError = RestockStore.describe(error)
        }
    }

    public var filteredItems: [Schemas.CatalogItemSummary] {
        let terms = search.lowercased().split(separator: " ").map(String.init)
        return items.filter { item in
            if item.hidden { return false }
            if let category, item.category != category { return false }
            if !showUnavailable && !item.status.available && item.status.unavailableReason == .laterPhase { return false }
            guard !terms.isEmpty else { return true }
            let haystack = ([item.title, item.summary, item.publisher ?? ""] + (item.tags ?? [])).joined(separator: " ").lowercased()
            return terms.allSatisfy(haystack.contains)
        }
    }

    public func items(in category: Schemas.CatalogCategory) -> [Schemas.CatalogItemSummary] {
        filteredItems.filter { $0.category == category }
    }

    public func item(id: String) -> Schemas.CatalogItemSummary? {
        items.first { $0.id == id }
    }

    public func isStocked(_ item: Schemas.CatalogItemSummary) -> Bool {
        !item.status.stockIds.isEmpty
    }

    /// Items with parameters need a region before they can be planned.
    public func needsRegion(_ item: Schemas.CatalogItemSummary) -> Bool {
        item.hasParams
    }

    public func defaultVariant(_ item: Schemas.CatalogItemSummary) -> Schemas.CatalogItemSummary.VariantsPayloadPayload? {
        item.variants.first { $0.id == item.defaultVariant } ?? item.variants.first
    }

    // MARK: Picks

    public func pick(_ item: Schemas.CatalogItemSummary, variant: String? = nil, region: Schemas.Region? = nil) {
        let pick = Pick(itemId: item.id, title: item.title, variant: variant ?? item.defaultVariant, region: region)
        if let index = picks.firstIndex(where: { $0.itemId == item.id }) {
            picks[index] = pick
        } else {
            picks.append(pick)
        }
    }

    public func unpick(_ itemId: String) {
        picks.removeAll { $0.itemId == itemId }
    }

    public func isPicked(_ itemId: String) -> Bool {
        picks.contains { $0.itemId == itemId }
    }

    public func clearPicks() {
        picks.removeAll()
    }

    /// The catalog sizes of the picks; the plan replaces these with resolved sizes.
    public var approxPickedBytes: Int64 {
        picks.reduce(0) { total, pick in
            let variant = item(id: pick.itemId)?.variants.first { $0.id == pick.variant }
            return total + (variant?.approxBytes ?? 0)
        }
    }

    public func planRequest() -> Schemas.PlanRequest {
        let changes = picks.map { pick in
            Schemas.PlanChange.add(.init(
                op: .add,
                itemId: pick.itemId,
                variant: pick.variant,
                params: pick.region.map { Schemas.Params(region: $0) },
                volumeId: targetVolumeId
            ))
        }
        return .init(changes: changes)
    }

    public static func kitRequest(_ kit: Schemas.Kit, region: Schemas.Region?, volumeId: String?) -> Schemas.PlanRequest {
        .init(kit: .init(id: kit.id, volumeId: volumeId, params: region.map { Schemas.Params(region: $0) }))
    }

    public static func removalRequest(_ entries: [Schemas.StockEntry]) -> Schemas.PlanRequest {
        .init(changes: entries.map { .remove(.init(op: .remove, stockId: $0.id)) })
    }

    public static func moveRequest(_ entry: Schemas.StockEntry, to volumeId: String) -> Schemas.PlanRequest {
        .init(changes: [.move(.init(op: .move, stockId: entry.id, volumeId: volumeId))])
    }

    public static func variantRequest(_ entry: Schemas.StockEntry, variant: String) -> Schemas.PlanRequest {
        .init(changes: [.change(.init(op: .change, stockId: entry.id, variant: variant))])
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

    public static func kitNeedsRegion(_ kit: Schemas.Kit) -> Bool {
        kit.needsParams?.contains("region") ?? false
    }
}
