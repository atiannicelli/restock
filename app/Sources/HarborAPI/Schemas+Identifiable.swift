import Foundation

public typealias Schemas = Components.Schemas

extension Schemas.StoreEntry: Identifiable {}
extension Schemas.Job: Identifiable {}
extension Schemas.Alert: Identifiable {}
extension Schemas.Dock: Identifiable {}
extension Schemas.Loadout: Identifiable {}
extension Schemas.SupplySummary: Identifiable {}
extension Schemas.CategoryInfo: Identifiable {}
extension Schemas.SeaworthyCheck: Identifiable {}
extension Schemas.SeaworthyRun: Identifiable {}
extension Schemas.Suggestion: Identifiable {}
extension Schemas.RegionEntry: Identifiable {}
extension Schemas.StowPlan: Identifiable {}
extension Schemas.AiModel: Identifiable { public var id: String { storeId } }
extension Schemas.Service: Identifiable {}
extension Schemas.PlannedChange: Identifiable { public var id: String { changeId } }
extension Schemas.DockPlan: Identifiable { public var id: String { dockId } }
extension Schemas.DockUsage: Identifiable { public var id: String { dockId } }
extension Schemas.CategoryBytes: Identifiable { public var id: Schemas.CatalogCategory { category } }
extension Schemas.StowPlanIssue: Identifiable { public var id: String { "\(code.rawValue):\(dockId ?? ""):\(changeId ?? "")" } }
extension Schemas.StowPlanModel: Identifiable { public var id: String { changeId ?? "\(supplyId):\(variant)" } }
extension Schemas.LanState.InterfacesPayloadPayload: Identifiable { public var id: String { name } }
extension Schemas.Variant: Identifiable {}
extension Schemas.Person: Identifiable {}
extension Schemas.MediaFolder: Identifiable { public var id: String { path } }
extension Schemas.MediaLibraryCount: Identifiable {}
extension Schemas.SupplySummary.VariantsPayloadPayload: Identifiable {}

extension Schemas.CatalogCategory: Identifiable {
    public var id: String { rawValue }
}

import OpenAPIRuntime

extension OpenAPIValueContainer {
    /// A JSON `null`, for patch fields where `null` means "back to the default".
    public static let null: OpenAPIValueContainer = {
        do { return try OpenAPIValueContainer(unvalidatedValue: nil) } catch { fatalError("null is always valid") }
    }()
}
