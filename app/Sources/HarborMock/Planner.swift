import Foundation
import OpenAPIRuntime
import HarborAPI

/// A request the planner rejects outright, reported as `422 invalid_params`.
public struct PlanRequestError: Error, Sendable {
    public var pointer: String
    public var message: String
}

/// The storage pre-flight from `docs/architecture.md`, computed from catalog sizes (`approx_bytes`) as the size
/// resolver's answer.
public struct MockPlanner: Sendable {
    /// The text the user confirms, chosen from the first reason as harbord does.
    public static func acknowledgementText(for reasons: [Schemas.Plan.AcknowledgementPayload.ReasonsPayloadPayload]) -> String {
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
        var change: Schemas.PlanChange
        var addedBy: Schemas.PlannedChange.AddedByPayload
        var itemId: String
        var variant: String
        var volumeId: String
    }

    /// Something occupying space on a volume after the plan.
    struct Occupant {
        var category: Schemas.CatalogCategory
        var stored: Int64
        var transient: Int64
        var runtime: Bool
        var changeId: String?
        var stockId: String?
    }

    public var catalog: MockCatalog
    public var state: MockState

    public init(catalog: MockCatalog, state: MockState) {
        self.catalog = catalog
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
    func stored(_ entry: Schemas.StockEntry) -> Int64 {
        if let bytes = entry.bytes, entry.state != .stocking, entry.state != .pending { return Int64(bytes) }
        guard let item = catalog.item(entry.itemId), let variant = variant(item, entry.variant) else {
            return Int64(entry.bytes ?? 0)
        }
        return stored(item, variant)
    }

    func transient(_ entry: Schemas.StockEntry) -> Int64 {
        guard let item = catalog.item(entry.itemId), let variant = variant(item, entry.variant) else {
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

    public static func volumeFit(headroom: Int64, steady: Int64) -> Schemas.FitStatus {
        if headroom < 0 { return .red }
        if Double(headroom) < Double(steady) * 0.1 { return .amber }
        return .green
    }

    public func reserve(for volume: Schemas.Volume) -> Int64 {
        if let override = volume.reserveOverrideBytes { return Int64(override) }
        let percent = Int64(Double(volume.capacityBytes) * state.settings.storage.reservePercent / 100)
        return max(percent, state.settings.storage.reserveMinBytes)
    }

    // MARK: Expanding the request

    var usableVolumes: [Schemas.Volume] {
        state.volumes.filter { $0.adopted && $0.state == .online }
    }

    func defaultVolume(for item: Schemas.Schema) -> String? {
        let usable = usableVolumes
        if item.storage.prefer == .fast, let models = usable.first(where: { $0.holdsModels }) { return models.id }
        return (usable.first { $0.primary } ?? usable.first)?.id
    }

    func validVolume(_ id: String, pointer: String) throws(PlanRequestError) -> String {
        guard let volume = state.volumes.first(where: { $0.id == id }) else {
            throw PlanRequestError(pointer: pointer, message: "No such volume.")
        }
        guard volume.adopted else {
            throw PlanRequestError(pointer: pointer, message: "\(volume.name) hasn't been set up for Snug Harbor yet.")
        }
        return id
    }

    /// Turns the request into planned changes, adding kit entries and the runtimes they require.
    func expand(_ request: Schemas.PlanRequest) throws(PlanRequestError) -> [Draft] {
        var drafts: [Draft] = []
        var counter = 0
        func nextId() -> String {
            counter += 1
            return "chg_\(counter)"
        }

        if let kit = request.kit {
            guard let definition = catalog.kits.first(where: { $0.id == kit.id }) else {
                throw PlanRequestError(pointer: "/kit/id", message: "No such kit.")
            }
            let kitVolume = try kit.volumeId.map { id throws(PlanRequestError) in
                try validVolume(id, pointer: "/kit/volume_id")
            }
            for entry in definition.items {
                guard let item = catalog.item(entry.item), let variant = variant(item, entry.variant) else { continue }
                let params = try kitParams(entry.params, selection: kit.params)
                let duplicate = state.stock.contains {
                    $0.itemId == item.id && $0.variant == variant.id && $0.params.region?.name == params?.region?.name
                }
                if duplicate { continue }
                guard let volumeId = kitVolume ?? defaultVolume(for: item) else {
                    throw PlanRequestError(pointer: "/kit/volume_id", message: "No drive is set up for Snug Harbor.")
                }
                let change = Schemas.AddChange(
                    op: .add, itemId: item.id, variant: variant.id, params: params, volumeId: volumeId,
                    schedule: entry.schedule)
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(change), addedBy: .kit, itemId: item.id,
                        variant: variant.id, volumeId: volumeId))
            }
        }

        for (index, change) in (request.changes ?? []).enumerated() {
            let pointer = "/changes/\(index)"
            switch change {
            case .add(var add):
                guard let item = catalog.item(add.itemId) else {
                    throw PlanRequestError(pointer: "\(pointer)/item_id", message: "No such item.")
                }
                guard let variant = variant(item, add.variant) else {
                    throw PlanRequestError(pointer: "\(pointer)/variant", message: "No such variant.")
                }
                for param in item.params ?? [] where param.required && param._type == .region {
                    if add.params?.region == nil {
                        throw PlanRequestError(pointer: "\(pointer)/params/region", message: "Choose a region.")
                    }
                }
                let volumeId: String
                if let requested = add.volumeId {
                    volumeId = try validVolume(requested, pointer: "\(pointer)/volume_id")
                } else if let chosen = defaultVolume(for: item) {
                    volumeId = chosen
                } else {
                    throw PlanRequestError(pointer: "\(pointer)/volume_id", message: "No drive is set up for Snug Harbor.")
                }
                add.variant = variant.id
                add.volumeId = volumeId
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(add), addedBy: .user, itemId: item.id, variant: variant.id,
                        volumeId: volumeId))
            case .change(let modify):
                guard let entry = state.stock.first(where: { $0.id == modify.stockId }) else {
                    throw PlanRequestError(pointer: "\(pointer)/stock_id", message: "No such stock entry.")
                }
                let wanted = modify.variant ?? entry.variant
                if let item = catalog.item(entry.itemId), variant(item, wanted) == nil {
                    throw PlanRequestError(pointer: "\(pointer)/variant", message: "No such variant.")
                }
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, itemId: entry.itemId, variant: wanted,
                        volumeId: entry.volumeId))
            case .move(let move):
                guard let entry = state.stock.first(where: { $0.id == move.stockId }) else {
                    throw PlanRequestError(pointer: "\(pointer)/stock_id", message: "No such stock entry.")
                }
                let volumeId = try validVolume(move.volumeId, pointer: "\(pointer)/volume_id")
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, itemId: entry.itemId,
                        variant: entry.variant, volumeId: volumeId))
            case .remove(let remove):
                guard let entry = state.stock.first(where: { $0.id == remove.stockId }) else {
                    throw PlanRequestError(pointer: "\(pointer)/stock_id", message: "No such stock entry.")
                }
                drafts.append(
                    Draft(
                        changeId: nextId(), change: change, addedBy: .user, itemId: entry.itemId,
                        variant: entry.variant, volumeId: entry.volumeId))
            }
        }

        var index = 0
        while index < drafts.count {
            let draft = drafts[index]
            index += 1
            guard case .add = draft.change, let item = catalog.item(draft.itemId) else { continue }
            for required in item.requires ?? [] {
                let have =
                    state.stock.contains { $0.itemId == required } || drafts.contains { $0.itemId == required }
                guard !have, let runtime = catalog.item(required) else { continue }
                let add = Schemas.AddChange(
                    op: .add, itemId: runtime.id, variant: runtime.defaultVariant, volumeId: draft.volumeId)
                drafts.append(
                    Draft(
                        changeId: nextId(), change: .add(add), addedBy: .requires, itemId: runtime.id,
                        variant: runtime.defaultVariant, volumeId: draft.volumeId))
            }
        }
        return drafts
    }

    func kitParams(
        _ params: OpenAPIObjectContainer?, selection: Schemas.Params?
    ) throws(PlanRequestError) -> Schemas.Params? {
        guard let params, !params.value.isEmpty else { return nil }
        var result = Schemas.Params(additionalProperties: .init())
        for (name, value) in params.value {
            if (value as? String) == "ask" {
                guard name == "region", let region = selection?.region else {
                    throw PlanRequestError(pointer: "/kit/params/\(name)", message: "This kit needs a \(name).")
                }
                result.region = region
            }
        }
        return result
    }

    // MARK: Computing the plan

    /// Builds a `ready` plan, or a `resolving` one with sizes pending when `resolving` is set.
    public func plan(
        id: String, request: Schemas.PlanRequest, createdAt: Date, now: Date, resolving: Bool = false
    ) throws(PlanRequestError) -> Schemas.Plan {
        let drafts = try expand(request)
        return plan(id: id, drafts: drafts, kitId: request.kit?.id, createdAt: createdAt, now: now, resolving: resolving)
    }

    /// Recomputes a plan after its changes were edited or a suggestion accepted.
    public func plan(
        id: String, changes: [Schemas.PlannedChange], kitId: String?, createdAt: Date, now: Date
    ) -> Schemas.Plan {
        let drafts = changes.map {
            Draft(
                changeId: $0.changeId, change: $0.change, addedBy: $0.addedBy, itemId: $0.itemId,
                variant: $0.variant, volumeId: $0.volumeId)
        }
        return plan(id: id, drafts: drafts, kitId: kitId, createdAt: createdAt, now: now, resolving: false)
    }

    func plan(
        id: String, drafts: [Draft], kitId: String?, createdAt: Date, now: Date, resolving: Bool
    ) -> Schemas.Plan {
        var planned: [Schemas.PlannedChange] = []
        var blockers: [Schemas.PlanIssue] = []
        var warnings: [Schemas.PlanIssue] = []
        var models: [Schemas.PlanModel] = []
        var occupants: [String: [Occupant]] = [:]
        var download: Int64 = 0
        var delta: Int64 = 0
        var estimates = false
        let offline = state.connectivity.state == .offline
        let budget = Self.modelBudget(
            memoryBytes: state.system.host.memoryBytes, gpuWorkingSetBytes: state.system.host.gpuWorkingSetBytes)

        let removed = Set(drafts.compactMap { draft -> String? in
            switch draft.change {
            case .remove(let change): change.stockId
            case .move(let change): change.stockId
            case .change(let change): change.stockId
            case .add: nil
            }
        })
        for entry in state.stock where !removed.contains(entry.id) {
            occupants[entry.volumeId, default: []].append(
                Occupant(
                    category: entry.category, stored: stored(entry), transient: transient(entry),
                    runtime: entry.category == .runtime, stockId: entry.id))
        }

        for draft in drafts {
            let item = catalog.item(draft.itemId)
            let variant = item.flatMap { self.variant($0, draft.variant) }
            let entry = stockEntry(for: draft.change)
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
                            "offline", 503, "Offline", detail: "Snug Harbor is offline, so the catalog's estimate is used."))
                    }
                    resolution.ramBytes = variant.ramBytes.map(Int64.init)
                    occupants[draft.volumeId, default: []].append(occupant)
                    if resolution.accuracy == .estimate { estimates = true }
                }
                download += resolution.downloadBytes ?? 0
                delta += resolution.deltaStoredBytes ?? 0

                if case .remove = draft.change {
                } else if item.category == .ai, let ram = variant.ramBytes {
                    let fit = Self.modelFit(ramBytes: Int64(ram), budget: budget)
                    models.append(
                        Schemas.PlanModel(
                            changeId: draft.changeId, itemId: item.id, variant: variant.id, ramBytes: Int64(ram),
                            gpuBudgetBytes: budget, fit: fit))
                    if fit == .tooLarge {
                        blockers.append(
                            Schemas.PlanIssue(
                                code: .modelTooLarge,
                                message:
                                    "\(item.title) \(variant.title) needs \(Self.gb(Int64(ram))) of memory for the GPU; this Mac can give it \(Self.gb(budget)).",
                                overridable: true, changeId: draft.changeId))
                    } else if fit == .tight {
                        warnings.append(
                            Schemas.PlanIssue(
                                code: .modelTight,
                                message: "\(item.title) \(variant.title) fits in memory, but leaves little room.",
                                changeId: draft.changeId))
                    }
                }
            }

            if let item, case .add(let add) = draft.change {
                if item.phase != .mvp {
                    blockers.append(
                        Schemas.PlanIssue(
                            code: .itemNotAvailable,
                            message: "\(item.title) arrives in a later version of Snug Harbor.", overridable: false,
                            changeId: draft.changeId))
                }
                if item.credentials != nil {
                    blockers.append(
                        Schemas.PlanIssue(
                            code: .credentialsRequired,
                            message: "\(item.title) needs an account; add your credentials first.",
                            overridable: false, changeId: draft.changeId))
                }
                let duplicate = state.stock.contains {
                    $0.itemId == item.id && $0.variant == draft.variant
                        && $0.params.region?.name == add.params?.region?.name
                }
                if duplicate {
                    blockers.append(
                        Schemas.PlanIssue(
                            code: .duplicateEntry, message: "\(item.title) is already in your stock.",
                            overridable: false, changeId: draft.changeId))
                }
            }
            if let item, item.licence.review == true {
                warnings.append(
                    Schemas.PlanIssue(
                        code: .licenceReview,
                        message: "The licence for \(item.title) is still being reviewed. Check it before sharing copies.",
                        changeId: draft.changeId))
            }

            planned.append(
                Schemas.PlannedChange(
                    changeId: draft.changeId, change: draft.change, addedBy: draft.addedBy, itemId: draft.itemId,
                    title: item?.title ?? entry?.title ?? draft.itemId,
                    category: item?.category ?? entry?.category ?? .reference,
                    variant: draft.variant, volumeId: draft.volumeId, licenceReview: item?.licence.review ?? false,
                    resolution: resolution))
        }

        var volumes: [Schemas.VolumePlan] = []
        for volume in usableVolumes {
            let after = occupants[volume.id] ?? []
            let used = state.stock.filter { $0.volumeId == volume.id }.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            let before = state.stock.filter { $0.volumeId == volume.id && $0.category != .runtime }
                .reduce(Int64(0)) { $0 + stored($1) }
            let steady = after.filter { !$0.runtime }.reduce(Int64(0)) { $0 + $1.stored }
            let overhead = after.filter(\.runtime).reduce(Int64(0)) { $0 + $1.stored }
            let largest = after.max { $0.transient < $1.transient }
            let peakExtra = largest?.transient ?? 0
            let peak = steady + overhead + peakExtra
            let reserve = reserve(for: volume)
            let available = volume.freeBytes + used
            let headroom = resolving ? 0 : available - (peak + reserve)
            let fit: Schemas.FitStatus = resolving ? .green : Self.volumeFit(headroom: headroom, steady: steady)
            let touched = drafts.contains { $0.volumeId == volume.id } || used > 0 || before > 0
            guard touched else { continue }
            volumes.append(
                Schemas.VolumePlan(
                    volumeId: volume.id, name: volume.name, capacityBytes: volume.capacityBytes,
                    freeBytes: volume.freeBytes, restockUsedBytes: used, availableBytes: available,
                    steadyBeforeBytes: before, steadyBytes: steady, overheadBytes: overhead,
                    peakExtraBytes: peakExtra,
                    peakExtraFrom: largest.map { .init(changeId: $0.changeId, stockId: $0.stockId) },
                    peakBytes: peak, reserveBytes: reserve, headroomBytes: headroom, fit: fit,
                    byCategory: Self.byCategory(after)))
        }

        if !resolving {
            for volume in volumes {
                switch volume.fit {
                case .red:
                    blockers.append(
                        Schemas.PlanIssue(
                            code: .volumeFull,
                            message:
                                "\(volume.name) needs \(Self.gb(-volume.headroomBytes)) more than it has free, after keeping \(Self.gb(volume.reserveBytes)) in reserve.",
                            overridable: true, volumeId: volume.volumeId))
                case .amber:
                    warnings.append(
                        Schemas.PlanIssue(
                            code: .volumeTight,
                            message:
                                "\(volume.name) will have \(Self.gb(volume.headroomBytes)) to spare. Restocks that grow may be skipped.",
                            volumeId: volume.volumeId))
                case .green:
                    break
                }
            }
            if estimates {
                warnings.append(
                    Schemas.PlanIssue(
                        code: .sizeEstimate, message: "Some sizes are estimates; the real download may differ."))
            }
        }

        let suggestions = resolving ? [] : suggest(drafts: drafts, volumes: volumes, models: models, budget: budget)
        let fit: Schemas.Plan.FitPayload =
            resolving
            ? .unknown
            : volumes.contains { $0.fit == .red } ? .red : volumes.contains { $0.fit == .amber } ? .amber : .green
        var reasons: [Schemas.Plan.AcknowledgementPayload.ReasonsPayloadPayload] = []
        if fit == .red { reasons.append(.overrideStorage) }
        if blockers.contains(where: { $0.code == .modelTooLarge }) { reasons.append(.overrideModel) }
        if planned.contains(where: \.licenceReview) { reasons.append(.licenceReview) }

        let bandwidth = state.bandwidthBps
        let categories = Self.byCategory(volumes.isEmpty ? [] : volumes.flatMap { volume in
            (occupants[volume.volumeId] ?? [])
        })
        return Schemas.Plan(
            id: id, status: resolving ? .resolving : .ready, fit: fit, createdAt: createdAt, updatedAt: now,
            expiresAt: createdAt.addingTimeInterval(24 * 3600), kitId: kitId, changes: planned, volumes: volumes,
            categories: categories,
            totals: .init(
                downloadBytes: download,
                storedAfterBytes: volumes.reduce(0) { $0 + $1.steadyBytes + $1.overheadBytes },
                storedDeltaBytes: delta,
                estimatedSeconds: bandwidth > 0 ? Int(download / Int64(bandwidth)) : nil,
                bandwidthBps: bandwidth, bandwidthSource: .measured, hasEstimates: estimates),
            models: models, blockers: blockers, warnings: warnings, suggestions: suggestions,
            acknowledgement: .init(
                required: !reasons.isEmpty, reasons: reasons, text: Self.acknowledgementText(for: reasons)))
    }

    func stockEntry(for change: Schemas.PlanChange) -> Schemas.StockEntry? {
        let id: String? =
            switch change {
            case .add: nil
            case .change(let change): change.stockId
            case .move(let change): change.stockId
            case .remove(let change): change.stockId
            }
        return id.flatMap { id in state.stock.first { $0.id == id } }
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
        drafts: [Draft], volumes: [Schemas.VolumePlan], models: [Schemas.PlanModel], budget: Int64
    ) -> [Schemas.Suggestion] {
        var suggestions: [Schemas.Suggestion] = []
        let tierOrder: [Schemas.Variant.TierPayload] = [.essential, .standard, .comprehensive]

        func smaller(_ item: Schemas.Schema, than current: Schemas.Variant) -> Schemas.Variant? {
            item.variants
                .filter { $0.approxBytes < current.approxBytes }
                .filter { (tierOrder.firstIndex(of: $0.tier) ?? 0) <= (tierOrder.firstIndex(of: current.tier) ?? 0) }
                .max { $0.approxBytes < $1.approxBytes }
        }

        func replacing(_ draft: Draft, variant: String? = nil, volumeId: String? = nil) -> Schemas.PlanChange {
            switch draft.change {
            case .add(var add):
                if let variant { add.variant = variant }
                if let volumeId { add.volumeId = volumeId }
                return .add(add)
            case .change(var modify):
                if let variant { modify.variant = variant }
                return .change(modify)
            default:
                return draft.change
            }
        }

        for volume in volumes where volume.fit == .red {
            let deficit = -volume.headroomBytes
            for draft in drafts where draft.volumeId == volume.volumeId {
                guard let item = catalog.item(draft.itemId), let current = variant(item, draft.variant) else {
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
                            savesBytes: saves, volumeId: volume.volumeId,
                            change: replacing(draft, variant: next.id), replacesChangeId: draft.changeId,
                            resolves: saves >= deficit))
                }
                if case .add = draft.change, item.category != .runtime {
                    let size = stored(item, current)
                    let target = volumes.first {
                        $0.volumeId != volume.volumeId && $0.fit != .red && $0.headroomBytes > size + transient(item, current)
                    }
                    if let target {
                        suggestions.append(
                            Schemas.Suggestion(
                                id: "", kind: .moveVolume, title: "Put \(item.title) on \(target.name)",
                                savesBytes: size, volumeId: volume.volumeId,
                                change: replacing(draft, volumeId: target.volumeId), replacesChangeId: draft.changeId,
                                resolves: size >= deficit))
                    }
                }
            }
            let removable = state.stock
                .filter { $0.volumeId == volume.volumeId && $0.category != .runtime }
                .filter { entry in !drafts.contains { stockEntry(for: $0.change)?.id == entry.id } }
                .sorted { stored($0) > stored($1) }
                .prefix(2)
            for entry in removable {
                let saves = stored(entry)
                suggestions.append(
                    Schemas.Suggestion(
                        id: "", kind: .remove, title: "Remove \(entry.title) (\(Self.gb(saves)))", savesBytes: saves,
                        volumeId: volume.volumeId, change: .remove(.init(op: .remove, stockId: entry.id)),
                        resolves: saves >= deficit))
            }
        }

        for model in models where model.fit == .tooLarge {
            guard let item = catalog.item(model.itemId),
                let draft = drafts.first(where: { $0.changeId == model.changeId })
            else { continue }
            let fitting = item.variants
                .filter { ($0.ramBytes.map(Int64.init) ?? .max) <= budget * 8 / 10 }
                .max { $0.approxBytes < $1.approxBytes }
            guard let fitting, let current = variant(item, model.variant) else { continue }
            suggestions.append(
                Schemas.Suggestion(
                    id: "", kind: .smallerModel, title: "Use \(item.title) \(fitting.title), which fits this Mac",
                    savesBytes: max(0, stored(item, current) - stored(item, fitting)), volumeId: draft.volumeId,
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
