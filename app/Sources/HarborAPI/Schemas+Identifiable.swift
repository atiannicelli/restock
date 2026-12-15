import Foundation

public typealias Schemas = Components.Schemas

extension Schemas.StockEntry: Identifiable {}
extension Schemas.Job: Identifiable {}
extension Schemas.Alert: Identifiable {}
extension Schemas.Volume: Identifiable {}
extension Schemas.Kit: Identifiable {}
extension Schemas.CatalogItemSummary: Identifiable {}
extension Schemas.CategoryInfo: Identifiable {}
extension Schemas.ReadinessCheck: Identifiable {}
extension Schemas.ReadinessRun: Identifiable {}
extension Schemas.Suggestion: Identifiable {}
extension Schemas.RegionEntry: Identifiable {}
extension Schemas.Plan: Identifiable {}
extension Schemas.AiModel: Identifiable { public var id: String { stockId } }
extension Schemas.Service: Identifiable {}
extension Schemas.PlannedChange: Identifiable { public var id: String { changeId } }
extension Schemas.VolumePlan: Identifiable { public var id: String { volumeId } }
extension Schemas.VolumeUsage: Identifiable { public var id: String { volumeId } }
extension Schemas.CategoryBytes: Identifiable { public var id: Schemas.CatalogCategory { category } }
extension Schemas.PlanIssue: Identifiable { public var id: String { "\(code.rawValue):\(volumeId ?? ""):\(changeId ?? "")" } }
extension Schemas.PlanModel: Identifiable { public var id: String { changeId ?? "\(itemId):\(variant)" } }
extension Schemas.LanState.InterfacesPayloadPayload: Identifiable { public var id: String { name } }
extension Schemas.Variant: Identifiable {}
extension Schemas.Person: Identifiable {}
extension Schemas.MediaFolder: Identifiable { public var id: String { path } }
extension Schemas.MediaLibraryCount: Identifiable {}
extension Schemas.CatalogItemSummary.VariantsPayloadPayload: Identifiable {}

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
