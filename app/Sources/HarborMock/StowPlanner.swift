import Foundation
import OpenAPIRuntime
import HarborAPI

/// A request the stow planner rejects outright, reported as `422 invalid_params`.
public struct StowPlanRequestError: Error, Sendable {
    public var pointer: String
    public var message: String
}

/// The storage stow plan from `docs/architecture.md`, computed from manifest sizes (`approx_bytes`) as the size
/// resolver's answer.
public struct MockStowPlanner: Sendable {
    /// The text the user confirms, chosen from the first reason as harbord does.
    public static func acknowledgementText(for reasons: [Schemas.StowPlan.AcknowledgementPayload.ReasonsPayloadPayload]) -> String {
        switch reasons.first {
        case .overrideStorage: "I understand this may fill the drive"
        case .overrideModel: "I understand this model may not run well on this Mac"
        case .licenceReview: "I understand some items' licences are still under review"
        case nil: ""
        }
    }
    static let gib: Int64 = 1 << 30

    struct Draft {
        var changeId: String
        var change: Schemas.StowPlanChange
        var addedBy: Schemas.PlannedChange.AddedByPayload
        var supplyId: String
        var variant: String
        var dockId: String
    }

    /// Something occupying space on a dock after the stow plan.
    struct Occupant {
        var category: Schemas.CatalogCategory
        var stored: Int64
        var transient: Int64
        var runtime: Bool
        var changeId: String?
        var storeId: String?
    }

    public var manifest: MockManifest
    public var state: MockState

    public init(manifest: MockManifest, state: MockState) {
        self.manifest = manifest
        self.state = state
    }

    // MARK: Sizes

    func variant(_ item: Schemas.Schema, _ id: String?) -> Schemas.Variant? {
        let wanted = id ?? item.defaultVariant
        return item.variants.first { $0.id == wanted }
    }

    func stored(_ item: Schemas.Schema, _ variant: Schemas.Variant) -> Int64 {
        let download = Double(variant.approxBytes)
        return Int64(download * (item.size.storedRatio ?? 1)) + Int64(item.size.overheadBytes ?? 0)
    }

    func transient(_ item: Schemas.Schema, _ variant: Schemas.Variant) -> Int64 {
        let download = Double(variant.approxBytes)
        return Int64(download + download * (item.size.workRatio ?? 0))
    }

    /// Bytes an existing entry occupies, or will once its first download finishes.
    func stored(_ entry: Schemas.StoreEntry) -> Int64 {
        if let bytes = entry.bytes, entry.state != .stowing, entry.state != .pending { return Int64(bytes) }
        guard let item = manifest.supply(entry.supplyId), let variant = variant(item, entry.variant) else {
            return Int64(entry.bytes ?? 0)
        }
        return stored(item, variant)
    }

    func transient(_ entry: Schemas.StoreEntry) -> Int64 {
        guard let item = manifest.supply(entry.supplyId), let variant = variant(item, entry.variant) else {
            return Int64(entry.bytes ?? 0)
        }
        return transient(item, variant)
    }

    public static func modelBudget(memoryBytes: Int64, gpuWorkingSetBytes: Int64) -> Int64 {
        let kept = max(4 * gib, memoryBytes / 4)
        return min(memoryBytes - kept, gpuWorkingSetBytes)
    }

    public static func modelFit(ramBytes: Int64, budget: Int64) -> Schemas.ModelFit {
        if Double(ramBytes) <= Double(budget) * 0.8 { return .fits }
        if ramBytes <= budget { return .tight }
        return .tooLarge
    }

    public static func dockFit(headroom: Int64, steady: Int64) -> Schemas.FitStatus {
        if headroom < 0 { return .red }
        if Double(headroom) < Double(steady) * 0.1 { return .amber }
        return .green
    }

    public func reserve(for dock: Schemas.Dock) -> Int64 {
        if let override = dock.reserveOverrideBytes { return Int64(override) }
        let percent = Int64(Double(dock.capacityBytes) * state.settings.storage.reservePercent / 100)
        return max(percent, state.settings.storage.reserveMinBytes)
    }

    // MARK: Expanding the request

    var usableDocks: [Schemas.Dock] {
        state.docks.filter { $0.adopted && $0.state == .online }
    }

    func defaultDock(for item: Schemas.Schema) -> String? {
        let usable = usableDocks
        if item.storage.prefer == .fast, let models = usable.first(where: { $0.holdsModels }) { return models.id }
        return (usable.first { $0.primary } ?? usable.first)?.id
    }

    func validDock(_ id: String, pointer: String) throws(StowPlanRequestError) -> String {
        guard let dock = state.docks.first(where: { $0.id == id }) else {
            throw StowPlanRequestError(pointer: pointer, message: "No such dock.")
        }
        guard dock.adopted else {
            throw StowPlanRequestError(pointer: pointer, message: "\(dock.name) hasn't been set up for Snug Harbor yet.")
        }
        return id
    }

    /// Turns the request into planned changes, adding loadout entries and the runtimes they require.
    func expand(_ request: Schemas.StowPlanRequest) throws(StowPlanRequestError) -> [Draft] {
        var drafts: [Draft] = []
        var counter = 0
        func nextId() -> String {
            counter += 1
            return "chg_\(counter)"
        }

        if let loadout = request.loadout {
            guard let definition = manifest.loadouts.first(where: { $0.id == loadout.id }) else {
                throw StowPlanRequestError(pointer: "/loadout/id", message: "No such loadout.")
            }
            let loadoutDock = try loadout.dockId.map { id throws(StowPlanRequestError) in
                try validDock(id, pointer: "/loadout/dock_id")
            }
            for entry in definition.items {
                guard let item = manifest.supply(entry.item), let variant = variant(item, entry.variant) else { continue }
                let params = try loadoutParams(entry.params, selection: loadout.params)
                let duplicate = state.stores.contains {
                    $0.supplyId == item.id && $0.variant == variant.id && $0.params.region?.name == params?.region?.name
                }
                if duplicate { continue }
                guard let dockId = loadoutDock ?? defaultDock(for: item) else {
                    throw StowPlanRequestError(pointer: "/loadout/dock_id", message: "No drive is set up for Snug Harbor.")
                }
                let change = Schemas.AddChange(
                    op: .add, supplyId: item.id, variant: variant.id, params: params, dockId: dockId,
                    schedule: entry.schedule)
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(change), addedBy: .loadout, supplyId: item.id,
                        variant: variant.id, dockId: dockId))
            }
        }

        for (index, change) in (request.changes ?? []).enumerated() {
            let pointer = "/changes/\(index)"
            switch change {
            case .add(var add):
                guard let item = manifest.supply(add.supplyId) else {
                    throw StowPlanRequestError(pointer: "\(pointer)/supply_id", message: "No such item.")
                }
                guard let variant = variant(item, add.variant) else {
                    throw StowPlanRequestError(pointer: "\(pointer)/variant", message: "No such variant.")
                }
                for param in item.params ?? [] where param.required && param._type == .region {
                    if add.params?.region == nil {
                        throw StowPlanRequestError(pointer: "\(pointer)/params/region", message: "Choose a region.")
                    }
                }
                let dockId: String
                if let requested = add.dockId {
                    dockId = try validDock(requested, pointer: "\(pointer)/dock_id")
                } else if let chosen = defaultDock(for: item) {
                    dockId = chosen
                } else {
                    throw StowPlanRequestError(pointer: "\(pointer)/dock_id", message: "No drive is set up for Snug Harbor.")
                }
                add.variant = variant.id
                add.dockId = dockId
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(add), addedBy: .user, supplyId: item.id, variant: variant.id,
                        dockId: dockId))
            case .change(let modify):
                guard let entry = state.stores.first(where: { $0.id == modify.storeId }) else {
                    throw StowPlanRequestError(pointer: "\(pointer)/store_id", message: "No such store entry.")
                }
                let wanted = modify.variant ?? entry.variant
                if let item = manifest.supply(entry.supplyId), variant(item, wanted) == nil {
                    throw StowPlanRequestError(pointer: "\(pointer)/variant", message: "No such variant.")
                }
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, supplyId: entry.supplyId, variant: wanted,
                        dockId: entry.dockId))
            case .move(let move):
                guard let entry = state.stores.first(where: { $0.id == move.storeId }) else {
                    throw StowPlanRequestError(pointer: "\(pointer)/store_id", message: "No such store entry.")
                }
                let dockId = try validDock(move.dockId, pointer: "\(pointer)/dock_id")
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, supplyId: entry.supplyId,
                        variant: entry.variant, dockId: dockId))
            case .remove(let remove):
                guard let entry = state.stores.first(where: { $0.id == remove.storeId }) else {
                    throw StowPlanRequestError(pointer: "\(pointer)/store_id", message: "No such store entry.")
                }
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, supplyId: entry.supplyId,
                        variant: entry.variant, dockId: entry.dockId))
            }
        }

        var index = 0
        while index < drafts.count {
            let draft = drafts[index]
            index += 1
            guard case .add = draft.change, let item = manifest.supply(draft.supplyId) else { continue }
            for required in item.requires ?? [] {
                let have =
                    state.stores.contains { $0.supplyId == required } || drafts.contains { $0.supplyId == required }
                guard !have, let runtime = manifest.supply(required) else { continue }
                let add = Schemas.AddChange(
                    op: .add, supplyId: runtime.id, variant: runtime.defaultVariant, dockId: draft.dockId)
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(add), addedBy: .requires, supplyId: runtime.id,
                        variant: runtime.defaultVariant, dockId: draft.dockId))
            }
        }
        return drafts
    }

    func loadoutParams(
        _ params: OpenAPIObjectContainer?, selection: Schemas.Params?
    ) throws(StowPlanRequestError) -> Schemas.Params? {
        guard let params, !params.value.isEmpty else { return nil }
        var result = Schemas.Params(additionalProperties: .init())
        for (name, value) in params.value {
            if (value as? String) == "ask" {
                guard name == "region", let region = selection?.region else {
                    throw StowPlanRequestError(pointer: "/loadout/params/\(name)", message: "This loadout needs a \(name).")
                }
                result.region = region
            }
        }
        return result
    }

    // MARK: Computing the stow plan

    /// Builds a `ready` stow plan, or a `resolving` one with sizes pending when `resolving` is set.
    public func stowPlan(
        id: String, request: Schemas.StowPlanRequest, createdAt: Date, now: Date, resolving: Bool = false
    ) throws(StowPlanRequestError) -> Schemas.StowPlan {
        let drafts = try expand(request)
        return stowPlan(id: id, drafts: drafts, loadoutId: request.loadout?.id, createdAt: createdAt, now: now, resolving: resolving)
    }

    /// Recomputes a stow plan after its changes were edited or a suggestion accepted.
    public func stowPlan(
        id: String, changes: [Schemas.PlannedChange], loadoutId: String?, createdAt: Date, now: Date
    ) -> Schemas.StowPlan {
        let drafts = changes.map {
            Draft(
                changeId: $0.changeId, change: $0.change, addedBy: $0.addedBy, supplyId: $0.supplyId,
                variant: $0.variant, dockId: $0.dockId)
        }
        return stowPlan(id: id, drafts: drafts, loadoutId: loadoutId, createdAt: createdAt, now: now, resolving: false)
    }

    func stowPlan(
        id: String, drafts: [Draft], loadoutId: String?, createdAt: Date, now: Date, resolving: Bool
    ) -> Schemas.StowPlan {
        var planned: [Schemas.PlannedChange] = []
        var blockers: [Schemas.StowPlanIssue] = []
        var warnings: [Schemas.StowPlanIssue] = []
        var models: [Schemas.StowPlanModel] = []
        var occupants: [String: [Occupant]] = [:]
        var download: Int64 = 0
        var delta: Int64 = 0
        var estimates = false
        let offline = state.connectivity.state == .offline
        let budget = Self.modelBudget(
            memoryBytes: state.system.host.memoryBytes, gpuWorkingSetBytes: state.system.host.gpuWorkingSetBytes)

        let removed = Set(drafts.compactMap { draft -> String? in
            switch draft.change {
            case .remove(let change): change.storeId
            case .move(let change): change.storeId
            case .change(let change): change.storeId
            case .add: nil
            }
        })
        for entry in state.stores where !removed.contains(entry.id) {
            occupants[entry.dockId, default: []].append(
                Occupant(
                    category: entry.category, stored: stored(entry), transient: transient(entry),
                    runtime: entry.category == .runtime, storeId: entry.id))
        }

        for draft in drafts {
            let item = manifest.supply(draft.supplyId)
            let variant = item.flatMap { self.variant($0, draft.variant) }
            let entry = storeEntry(for: draft.change)
            var resolution = Schemas.PlannedChange.ResolutionPayload(state: resolving ? .pending : .resolved)

            if let item, let variant, !resolving {
                let accuracy: Schemas.PlannedChange.ResolutionPayload.AccuracyPayload =
                    item.size.accuracy == .exact ? .exact : .estimate
                var occupant = Occupant(
                    category: item.category, stored: stored(item, variant), transient: transient(item, variant),
                    runtime: item.category == .runtime, changeId: draft.changeId)
                switch draft.change {
                case .add:
                    resolution.downloadBytes = Int64(variant.approxBytes)
                    resolution.deltaStoredBytes = occupant.stored
                case .change:
                    let old = entry.map(stored) ?? 0
                    resolution.downloadBytes = Int64(variant.approxBytes)
                    resolution.deltaStoredBytes = occupant.stored - old
                case .move:
                    let bytes = entry.map(stored) ?? occupant.stored
                    occupant.stored = bytes
                    occupant.transient = bytes
                    resolution.downloadBytes = 0
                    resolution.deltaStoredBytes = 0
                case .remove:
                    resolution.state = .notNeeded
                    resolution.deltaStoredBytes = -(entry.map(stored) ?? 0)
                }
                if resolution.state == .resolved {
                    let fallback = offline && (resolution.downloadBytes ?? 0) > 0
                    resolution.version = fallback ? nil : "\(variant.id)-2026-12"
                    resolution.storedBytes = occupant.stored
                    resolution.transientBytes = occupant.transient
                    resolution.accuracy = fallback ? .estimate : accuracy
                    resolution.fallback = fallback
                    if fallback {
                        resolution.error = .init(value1: MockAdminAPI.problem(
                            "offline", 503, "Offline", detail: "Snug Harbor is offline, so the manifest's estimate is used."))
                    }
                    resolution.ramBytes = variant.ramBytes.map(Int64.init)
                    occupants[draft.dockId, default: []].append(occupant)
                    if resolution.accuracy == .estimate { estimates = true }
                }
                download += resolution.downloadBytes ?? 0
                delta += resolution.deltaStoredBytes ?? 0

                if case .remove = draft.change {
                } else if item.category == .ai, let ram = variant.ramBytes {
                    let fit = Self.modelFit(ramBytes: Int64(ram), budget: budget)
                    models.append(
                        Schemas.StowPlanModel(
                            changeId: draft.changeId, supplyId: item.id, variant: variant.id, ramBytes: Int64(ram),
                            gpuBudgetBytes: budget, fit: fit))
                    if fit == .tooLarge {
                        blockers.append(
                            Schemas.StowPlanIssue(
                                code: .modelTooLarge,
                                message:
                                    "\(item.title) \(variant.title) needs \(Self.gb(Int64(ram))) of memory for the GPU; this Mac can give it \(Self.gb(budget)).",
                                overridable: true, changeId: draft.changeId))
                    } else if fit == .tight {
                        warnings.append(
                            Schemas.StowPlanIssue(
                                code: .modelTight,
                                message: "\(item.title) \(variant.title) fits in memory, but leaves little room.",
                                changeId: draft.changeId))
                    }
                }
            }

            if let item, case .add(let add) = draft.change {
                if item.phase != .mvp {
                    blockers.append(
                        Schemas.StowPlanIssue(
                            code: .itemNotAvailable,
                            message: "\(item.title) arrives in a later version of Snug Harbor.", overridable: false,
                            changeId: draft.changeId))
                }
                if item.credentials != nil {
                    blockers.append(
                        Schemas.StowPlanIssue(
                            code: .credentialsRequired,
                            message: "\(item.title) needs an account; add your credentials first.",
                            overridable: false, changeId: draft.changeId))
                }
                let duplicate = state.stores.contains {
                    $0.supplyId == item.id && $0.variant == draft.variant
                        && $0.params.region?.name == add.params?.region?.name
                }
                if duplicate {
                    blockers.append(
                        Schemas.StowPlanIssue(
                            code: .duplicateEntry, message: "\(item.title) is already in your stores.",
                            overridable: false, changeId: draft.changeId))
                }
            }
            if let item, item.licence.review == true {
                warnings.append(
                    Schemas.StowPlanIssue(
                        code: .licenceReview,
                        message: "The licence for \(item.title) is still being reviewed. Check it before sharing copies.",
                        changeId: draft.changeId))
            }

            planned.append(
                Schemas.PlannedChange(
                    changeId: draft.changeId, change: draft.change, addedBy: draft.addedBy, supplyId: draft.supplyId,
                    title: item?.title ?? entry?.title ?? draft.supplyId,
                    category: item?.category ?? entry?.category ?? .reference,
                    variant: draft.variant, dockId: draft.dockId, licenceReview: item?.licence.review ?? false,
                    resolution: resolution))
        }

        var docks: [Schemas.DockPlan] = []
        for dock in usableDocks {
            let after = occupants[dock.id] ?? []
            let used = state.stores.filter { $0.dockId == dock.id }.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            let before = state.stores.filter { $0.dockId == dock.id && $0.category != .runtime }
                .reduce(Int64(0)) { $0 + stored($1) }
            let steady = after.filter { !$0.runtime }.reduce(Int64(0)) { $0 + $1.stored }
            let overhead = after.filter(\.runtime).reduce(Int64(0)) { $0 + $1.stored }
            let largest = after.max { $0.transient < $1.transient }
            let peakExtra = largest?.transient ?? 0
            let peak = steady + overhead + peakExtra
            let reserve = reserve(for: dock)
            let available = dock.freeBytes + used
            let headroom = resolving ? 0 : available - (peak + reserve)
            let fit: Schemas.FitStatus = resolving ? .green : Self.dockFit(headroom: headroom, steady: steady)
            let touched = drafts.contains { $0.dockId == dock.id } || used > 0 || before > 0
            guard touched else { continue }
            docks.append(
                Schemas.DockPlan(
                    dockId: dock.id, name: dock.name, capacityBytes: dock.capacityBytes,
                    freeBytes: dock.freeBytes, storesUsedBytes: used, availableBytes: available,
                    steadyBeforeBytes: before, steadyBytes: steady, overheadBytes: overhead,
                    peakExtraBytes: peakExtra,
                    peakExtraFrom: largest.map { .init(changeId: $0.changeId, storeId: $0.storeId) },
                    peakBytes: peak, reserveBytes: reserve, headroomBytes: headroom, fit: fit,
                    byCategory: Self.byCategory(after)))
        }

        if !resolving {
            for dock in docks {
                switch dock.fit {
                case .red:
                    blockers.append(
                        Schemas.StowPlanIssue(
                            code: .dockFull,
                            message:
                                "\(dock.name) needs \(Self.gb(-dock.headroomBytes)) more than it has free, after keeping \(Self.gb(dock.reserveBytes)) in reserve.",
                            overridable: true, dockId: dock.dockId))
                case .amber:
                    warnings.append(
                        Schemas.StowPlanIssue(
                            code: .dockTight,
                            message:
                                "\(dock.name) will have \(Self.gb(dock.headroomBytes)) to spare. Resupplies that grow may be skipped.",
                            dockId: dock.dockId))
                case .green:
                    break
                }
            }
            if estimates {
                warnings.append(
                    Schemas.StowPlanIssue(
                        code: .sizeEstimate, message: "Some sizes are estimates; the real download may differ."))
            }
        }

        let suggestions = resolving ? [] : suggest(drafts: drafts, docks: docks, models: models, budget: budget)
        let fit: Schemas.StowPlan.FitPayload =
            resolving
            ? .unknown
            : docks.contains { $0.fit == .red } ? .red : docks.contains { $0.fit == .amber } ? .amber : .green
        var reasons: [Schemas.StowPlan.AcknowledgementPayload.ReasonsPayloadPayload] = []
        if fit == .red { reasons.append(.overrideStorage) }
        if blockers.contains(where: { $0.code == .modelTooLarge }) { reasons.append(.overrideModel) }
        if planned.contains(where: \.licenceReview) { reasons.append(.licenceReview) }

        let bandwidth = state.bandwidthBps
        let categories = Self.byCategory(docks.isEmpty ? [] : docks.flatMap { dock in
            (occupants[dock.dockId] ?? [])
        })
        return Schemas.StowPlan(
            id: id, status: resolving ? .resolving : .ready, fit: fit, createdAt: createdAt, updatedAt: now,
            expiresAt: createdAt.addingTimeInterval(24 * 3600), loadoutId: loadoutId, changes: planned, docks: docks,
            categories: categories,
            totals: .init(
                downloadBytes: download,
                storedAfterBytes: docks.reduce(0) { $0 + $1.steadyBytes + $1.overheadBytes },
                storedDeltaBytes: delta,
                estimatedSeconds: bandwidth > 0 ? Int(download / Int64(bandwidth)) : nil,
                bandwidthBps: bandwidth, bandwidthSource: .measured, hasEstimates: estimates),
            models: models, blockers: blockers, warnings: warnings, suggestions: suggestions,
            acknowledgement: .init(
                required: !reasons.isEmpty, reasons: reasons, text: Self.acknowledgementText(for: reasons)))
    }

    func storeEntry(for change: Schemas.StowPlanChange) -> Schemas.StoreEntry? {
        let id: String? =
            switch change {
            case .add: nil
            case .change(let change): change.storeId
            case .move(let change): change.storeId
            case .remove(let change): change.storeId
            }
        return id.flatMap { id in state.stores.first { $0.id == id } }
    }

    static func byCategory(_ occupants: [Occupant]) -> [Schemas.CategoryBytes] {
        var totals: [Schemas.CatalogCategory: (Int64, Int)] = [:]
        for occupant in occupants {
            let current = totals[occupant.category] ?? (0, 0)
            totals[occupant.category] = (current.0 + occupant.stored, current.1 + 1)
        }
        return totals.map { Schemas.CategoryBytes(category: $0.key, bytes: $0.value.0, count: $0.value.1) }
            .sorted { $0.bytes > $1.bytes }
    }

    static func gb(_ bytes: Int64) -> String {
        ByteCountFormatter.string(fromByteCount: bytes, countStyle: .file)
    }

    // MARK: Suggestions

    func suggest(
        drafts: [Draft], docks: [Schemas.DockPlan], models: [Schemas.StowPlanModel], budget: Int64
    ) -> [Schemas.Suggestion] {
        var suggestions: [Schemas.Suggestion] = []
        let tierOrder: [Schemas.Variant.TierPayload] = [.essential, .standard, .comprehensive]

        func smaller(_ item: Schemas.Schema, than current: Schemas.Variant) -> Schemas.Variant? {
            item.variants
                .filter { $0.approxBytes < current.approxBytes }
                .filter { (tierOrder.firstIndex(of: $0.tier) ?? 0) <= (tierOrder.firstIndex(of: current.tier) ?? 0) }
                .max { $0.approxBytes < $1.approxBytes }
        }

        func replacing(_ draft: Draft, variant: String? = nil, dockId: String? = nil) -> Schemas.StowPlanChange {
            switch draft.change {
            case .add(var add):
                if let variant { add.variant = variant }
                if let dockId { add.dockId = dockId }
                return .add(add)
            case .change(var modify):
                if let variant { modify.variant = variant }
                return .change(modify)
            default:
                return draft.change
            }
        }

        for dock in docks where dock.fit == .red {
            let deficit = -dock.headroomBytes
            for draft in drafts where draft.dockId == dock.dockId {
                guard let item = manifest.supply(draft.supplyId), let current = variant(item, draft.variant) else {
                    continue
                }
                if case .add = draft.change {} else if case .change = draft.change {} else { continue }
                if item.category != .ai, let next = smaller(item, than: current) {
                    let saves = stored(item, current) - stored(item, next)
                    let kind: Schemas.Suggestion.KindPayload = item.category == .maps ? .lowerZoom : .smallerVariant
                    suggestions.append(
                        Schemas.Suggestion(
                            id: "", kind: kind,
                            title: "Use a smaller \(item.title): \(next.title), not \(current.title)",
                            savesBytes: saves, dockId: dock.dockId,
                            change: replacing(draft, variant: next.id), replacesChangeId: draft.changeId,
                            resolves: saves >= deficit))
                }
                if case .add = draft.change, item.category != .runtime {
                    let size = stored(item, current)
                    let target = docks.first {
                        $0.dockId != dock.dockId && $0.fit != .red && $0.headroomBytes > size + transient(item, current)
                    }
                    if let target {
                        suggestions.append(
                            Schemas.Suggestion(
                                id: "", kind: .moveDock, title: "Put \(item.title) on \(target.name)",
                                savesBytes: size, dockId: dock.dockId,
                                change: replacing(draft, dockId: target.dockId), replacesChangeId: draft.changeId,
                                resolves: size >= deficit))
                    }
                }
            }
            let removable = state.stores
                .filter { $0.dockId == dock.dockId && $0.category != .runtime }
                .filter { entry in !drafts.contains { storeEntry(for: $0.change)?.id == entry.id } }
                .sorted { stored($0) > stored($1) }
                .prefix(2)
            for entry in removable {
                let saves = stored(entry)
                suggestions.append(
                    Schemas.Suggestion(
                        id: "", kind: .remove, title: "Remove \(entry.title) (\(Self.gb(saves)))", savesBytes: saves,
                        dockId: dock.dockId, change: .remove(.init(op: .remove, storeId: entry.id)),
                        resolves: saves >= deficit))
            }
        }

        for model in models where model.fit == .tooLarge {
            guard let item = manifest.supply(model.supplyId),
                let draft = drafts.first(where: { $0.changeId == model.changeId })
            else { continue }
            let fitting = item.variants
                .filter { ($0.ramBytes.map(Int64.init) ?? .max) <= budget * 8 / 10 }
                .max { $0.approxBytes < $1.approxBytes }
            guard let fitting, let current = variant(item, model.variant) else { continue }
            suggestions.append(
                Schemas.Suggestion(
                    id: "", kind: .smallerModel, title: "Use \(item.title) \(fitting.title), which fits this Mac",
                    savesBytes: max(0, stored(item, current) - stored(item, fitting)), dockId: draft.dockId,
                    change: replacing(draft, variant: fitting.id), replacesChangeId: draft.changeId, resolves: true))
        }

        suggestions.sort { lhs, rhs in
            if (lhs.resolves ?? false) != (rhs.resolves ?? false) { return lhs.resolves ?? false }
            return lhs.savesBytes > rhs.savesBytes
        }
        return suggestions.prefix(8).enumerated().map { index, suggestion in
            var suggestion = suggestion
            suggestion.id = "sug_\(index + 1)"
            return suggestion
        }
    }
}
