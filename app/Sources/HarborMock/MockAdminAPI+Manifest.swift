import Foundation
import OpenAPIRuntime
import HarborAPI

// MARK: Manifest

extension MockAdminAPI {
    func status(of item: Schemas.Schema) -> Schemas.SupplyStatus {
        let reason: Schemas.SupplyStatus.UnavailableReasonPayload? =
            if item.phase != .mvp && item.serve.service != .jellyfin && item.serve.service != .immich { .laterPhase }
            else if item.credentials != nil && !credentials.contains(item.id) { .credentialsRequired }
            else { nil }
        var modelFit: [Schemas.SupplyStatus.ModelFitPayloadPayload]?
        if item.model != nil {
            let budget = MockStowPlanner.modelBudget(
                memoryBytes: state.system.host.memoryBytes, gpuWorkingSetBytes: state.system.host.gpuWorkingSetBytes)
            modelFit = item.variants.compactMap { variant in
                variant.ramBytes.map {
                    .init(variant: variant.id, ramBytes: Int64($0), fit: MockStowPlanner.modelFit(ramBytes: Int64($0), budget: budget))
                }
            }
        }
        return Schemas.SupplyStatus(
            available: reason == nil, unavailableReason: reason,
            storeIds: state.stores.filter { $0.supplyId == item.id }.map(\.id), retired: false,
            credentialsSet: item.credentials == nil ? nil : credentials.contains(item.id), modelFit: modelFit)
    }

    func summary(of item: Schemas.Schema) -> Schemas.SupplySummary {
        Schemas.SupplySummary(
            id: item.id, title: item.title, summary: item.summary, category: item.category,
            phase: Schemas.Phase(rawValue: item.phase.rawValue) ?? .mvp, hidden: item.hidden ?? false,
            tags: item.tags, languages: item.languages, publisher: item.publisher,
            defaultVariant: item.defaultVariant,
            variants: item.variants.map {
                .init(
                    id: $0.id, title: $0.title, tier: Schemas.Tier(rawValue: $0.tier.rawValue) ?? .standard,
                    approxBytes: Int64($0.approxBytes), ramBytes: $0.ramBytes.map(Int64.init))
            },
            licence: .init(spdx: item.licence.spdx, name: item.licence.name, review: item.licence.review ?? false),
            hasParams: !(item.params ?? []).isEmpty, requires: item.requires, custom: false, status: status(of: item))
    }

    func loadout(_ definition: MockManifest.LoadoutDefinition) -> Schemas.Loadout {
        var approx: Int64 = 0
        var needsRegion = false
        let items: [Schemas.Loadout.ItemsPayloadPayload] = definition.items.map { entry in
            if let item = manifest.supply(entry.item),
               let variant = item.variants.first(where: { $0.id == (entry.variant ?? item.defaultVariant) }) {
                approx += Int64(variant.approxBytes)
            }
            if let params = entry.params, params.value.values.contains(where: { ($0 as? String) == "ask" }) {
                needsRegion = true
            }
            return .init(
                item: entry.item, variant: entry.variant,
                params: entry.params.map { .init(additionalProperties: $0) }, schedule: entry.schedule)
        }
        return Schemas.Loadout(
            id: definition.id, title: definition.title, summary: definition.summary,
            description: definition.description, phase: definition.phase, driveBytes: definition.driveBytes,
            targetBytes: definition.targetBytes, approxBytes: approx, needsParams: needsRegion ? ["region"] : nil,
            items: items)
    }

    public func getManifest(_ input: Operations.GetManifest.Input) async throws -> Operations.GetManifest.Output {
        .ok(.init(body: .json(manifestInfo)))
    }

    public func syncManifest(_ input: Operations.SyncManifest.Input) async throws -> Operations.SyncManifest.Output {
        let now = Date()
        manifestInfo.lastSyncAt = now
        manifestInfo.nextSyncAt = now.addingTimeInterval(24 * 3600)
        guard state.connectivity.state == .online else {
            let problem = Self.problem("offline", 503, "Offline", detail: "The Mac is offline, so the manifest can't be checked.")
            manifestInfo.lastSyncResult = .failed
            manifestInfo.lastSyncError = problem
            return .ok(.init(body: .json(.init(result: .failed, manifest: manifestInfo, error: .init(value1: problem)))))
        }
        manifestInfo.lastSyncResult = .notModified
        manifestInfo.lastSyncError = nil
        return .ok(.init(body: .json(.init(result: .notModified, manifest: manifestInfo))))
    }

    public func listCategories(_ input: Operations.ListCategories.Input) async throws -> Operations.ListCategories.Output {
        let categories = Schemas.CatalogCategory.allCases.map { category in
            let titles = MockManifest.categoryTitles[category] ?? (category.rawValue.capitalized, "")
            return Schemas.CategoryInfo(
                id: category, title: titles.0, description: titles.1,
                itemCount: manifest.supplies.filter { $0.category == category && $0.hidden != true }.count)
        }
        return .ok(.init(body: .json(.init(categories: categories))))
    }

    public func listSupplies(_ input: Operations.ListSupplies.Input) async throws -> Operations.ListSupplies.Output {
        let query = input.query
        let text = query.q?.lowercased()
        let items = manifest.supplies.filter { item in
            if query.includeHidden != true && item.hidden == true { return false }
            if let category = query.category, item.category != category { return false }
            if let phase = query.phase, item.phase.rawValue != phase.rawValue { return false }
            if let stowed = query.stowed, state.stores.contains(where: { $0.supplyId == item.id }) != stowed { return false }
            if let text, !text.isEmpty {
                let haystack = ([item.id, item.title, item.summary, item.publisher ?? ""] + (item.tags ?? []))
                    .joined(separator: " ").lowercased()
                if !haystack.contains(text) { return false }
            }
            return true
        }
        return .ok(.init(body: .json(.init(items: items.map(summary(of:))))))
    }

    public func getSupply(_ input: Operations.GetSupply.Input) async throws -> Operations.GetSupply.Output {
        guard let item = manifest.supply(input.path.supplyId) else { return .notFound(Self.notFound("supply")) }
        return .ok(.init(body: .json(.init(item: item, custom: false, status: status(of: item)))))
    }

    public func resolveSupply(_ input: Operations.ResolveSupply.Input) async throws -> Operations.ResolveSupply.Output {
        guard let item = manifest.supply(input.path.supplyId) else { return .notFound(Self.notFound("supply")) }
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        guard let variant = item.variants.first(where: { $0.id == (body.variant ?? item.defaultVariant) }) else {
            return .unprocessableContent(Self.invalid("/variant", "\(item.title) has no such variant."))
        }
        if item.params?.contains(where: { $0._type == .region && $0.required }) == true, body.params?.region == nil {
            return .unprocessableContent(Self.invalid("/params/region", "Choose a region first."))
        }
        guard state.connectivity.state == .online else {
            return .badGateway(.init(body: .applicationProblemJson(Self.problem(
                "source_unreachable", 502, "Source unreachable", detail: "\(item.publisher ?? item.title) couldn't be reached."))))
        }
        let stowPlanner = stowPlanner
        return .ok(.init(body: .json(Schemas.SizeResolution(
            supplyId: item.id, variant: variant.id, version: Self.releaseVersion(Date()),
            downloadBytes: Int64(variant.approxBytes), storedBytes: stowPlanner.stored(item, variant),
            transientBytes: stowPlanner.transient(item, variant),
            accuracy: item.size.accuracy == .exact ? .exact : .estimate, fallback: false,
            ramBytes: variant.ramBytes.map(Int64.init), resolvedAt: Date()))))
    }

    public func setItemCredentials(_ input: Operations.SetItemCredentials.Input) async throws -> Operations.SetItemCredentials.Output {
        guard let item = manifest.supply(input.path.supplyId) else { return .notFound(Self.notFound("supply")) }
        guard item.credentials != nil else {
            return .unprocessableContent(Self.invalid("", "\(item.title) doesn't need credentials."))
        }
        credentials.insert(item.id)
        return .noContent(.init())
    }

    public func deleteItemCredentials(_ input: Operations.DeleteItemCredentials.Input) async throws -> Operations.DeleteItemCredentials.Output {
        guard manifest.supply(input.path.supplyId) != nil else { return .notFound(Self.notFound("supply")) }
        credentials.remove(input.path.supplyId)
        return .noContent(.init())
    }

    public func listLoadouts(_ input: Operations.ListLoadouts.Input) async throws -> Operations.ListLoadouts.Output {
        .ok(.init(body: .json(.init(loadouts: manifest.loadouts.map(loadout)))))
    }

    public func getLoadout(_ input: Operations.GetLoadout.Input) async throws -> Operations.GetLoadout.Output {
        guard let definition = manifest.loadouts.first(where: { $0.id == input.path.loadoutId }) else {
            return .notFound(Self.notFound("loadout"))
        }
        return .ok(.init(body: .json(loadout(definition))))
    }

    public func listCustomCargo(_ input: Operations.ListCustomCargo.Input) async throws -> Operations.ListCustomCargo.Output {
        .ok(.init(body: .json(.init(items: []))))
    }

    public func createCustomCargo(_ input: Operations.CreateCustomCargo.Input) async throws -> Operations.CreateCustomCargo.Output {
        let (status, payload) = Self.notImplemented("custom cargo")
        return .undocumented(statusCode: status, payload)
    }

    public func replaceCustomCargo(_ input: Operations.ReplaceCustomCargo.Input) async throws -> Operations.ReplaceCustomCargo.Output {
        .notFound(Self.notFound("custom cargo"))
    }

    public func deleteCustomCargo(_ input: Operations.DeleteCustomCargo.Input) async throws -> Operations.DeleteCustomCargo.Output {
        .notFound(Self.notFound("custom cargo"))
    }

    static let regions: [Schemas.RegionEntry] = [
        country("us", "United States", "US", [-125.0, 24.4, -66.9, 49.4]),
        state("us-ca", "California", [-124.5, 32.5, -114.1, 42.0]),
        state("us-or", "Oregon", [-124.6, 41.9, -116.5, 46.3]),
        state("us-wa", "Washington", [-124.8, 45.5, -116.9, 49.0]),
        state("us-ny", "New York", [-79.8, 40.5, -71.8, 45.0]),
        state("us-tx", "Texas", [-106.6, 25.8, -93.5, 36.5]),
        country("ca", "Canada", "CA", [-141.0, 41.7, -52.6, 83.1]),
        country("gb", "United Kingdom", "GB", [-8.6, 49.9, 1.8, 60.9]),
        country("de", "Germany", "DE", [5.9, 47.3, 15.0, 55.1], localName: "Deutschland"),
        country("fr", "France", "FR", [-5.1, 41.3, 9.6, 51.1]),
        country("jp", "Japan", "JP", [122.9, 24.0, 153.99, 45.6], localName: "日本"),
        country("au", "Australia", "AU", [112.9, -43.7, 153.7, -10.6]),
        country("nz", "New Zealand", "NZ", [166.4, -47.3, 178.6, -34.4], localName: "Aotearoa"),
    ]

    private static func country(
        _ id: String, _ name: String, _ code: String, _ bbox: [Double], localName: String? = nil
    ) -> Schemas.RegionEntry {
        .init(id: id, name: name, subtype: .country, country: code, localName: localName, adminLevel: 0, bbox: bbox)
    }

    private static func state(_ id: String, _ name: String, _ bbox: [Double]) -> Schemas.RegionEntry {
        .init(
            id: id, name: name, subtype: .region, country: "US", parentName: "United States", parentId: "us",
            adminLevel: 1, bbox: bbox)
    }

    public func listRegions(_ input: Operations.ListRegions.Input) async throws -> Operations.ListRegions.Output {
        let query = input.query
        let text = query.q?.lowercased() ?? ""
        let regions = Self.regions.filter { region in
            if let country = query.country, region.country.caseInsensitiveCompare(country) != .orderedSame { return false }
            if let subtype = query.subtype, region.subtype.rawValue != subtype.rawValue { return false }
            return text.isEmpty || [region.name, region.localName ?? ""].contains { $0.lowercased().contains(text) }
        }
        return .ok(.init(body: .json(.init(regions: Array(regions.prefix(query.limit ?? 50))))))
    }
}

// MARK: Stow

extension MockAdminAPI {
    public func listStores(_ input: Operations.ListStores.Input) async throws -> Operations.ListStores.Output {
        let query = input.query
        let entries = state.stores.filter { entry in
            if let wanted = query.state, entry.state != wanted { return false }
            if let dock = query.dockId, entry.dockId != dock { return false }
            if let category = query.category, entry.category != category { return false }
            return true
        }
        let bytes = entries.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
        return .ok(.init(body: .json(.init(entries: entries, totals: .init(count: entries.count, bytes: bytes)))))
    }

    public func getStoreEntry(_ input: Operations.GetStoreEntry.Input) async throws -> Operations.GetStoreEntry.Output {
        guard let index = storeIndex(input.path.storeId) else { return .notFound(Self.notFound("store entry")) }
        return .ok(.init(body: .json(state.stores[index])))
    }

    static func effective(_ schedule: Schemas.CatalogSchedule, source: Schemas.EffectiveSchedule.SourcePayload, paused: Bool) -> Schemas.EffectiveSchedule {
        Schemas.EffectiveSchedule(
            kind: Schemas.EffectiveSchedule.KindPayload(rawValue: schedule.kind.rawValue) ?? .manual,
            checkEvery: schedule.checkEvery, every: schedule.every,
            window: schedule.window.map { .init(start: $0.start, end: $0.end) }, source: source, paused: paused)
    }

    public func updateStoreEntry(_ input: Operations.UpdateStoreEntry.Input) async throws -> Operations.UpdateStoreEntry.Output {
        guard let index = storeIndex(input.path.storeId) else { return .notFound(Self.notFound("store entry")) }
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        var entry = state.stores[index]
        let paused = patch.paused ?? entry.schedule.paused
        switch patch.schedule {
        case .CatalogSchedule(let value):
            if value.kind == .interval && value.every == nil {
                return .unprocessableContent(Self.invalid("/schedule/every", "An interval schedule needs `every`."))
            }
            if value.kind == .onRelease && value.checkEvery == nil {
                return .unprocessableContent(Self.invalid("/schedule/check_every", "An on-release schedule needs `check_every`."))
            }
            entry.schedule = Self.effective(value, source: .user, paused: paused)
        case .ExplicitNull:
            if let item = manifest.supply(entry.supplyId) {
                entry.schedule = Self.effective(item.schedule, source: .manifest, paused: paused)
            }
        case nil:
            entry.schedule.paused = paused
        }
        switch patch.label {
        case .case1(let label): entry.label = label.isEmpty ? nil : label
        case .ExplicitNull: entry.label = nil
        case nil: break
        }
        if entry.schedule.paused || entry.schedule.kind == .manual {
            entry.nextCheckAt = nil
        } else if entry.nextCheckAt == nil {
            entry.nextCheckAt = Date().addingTimeInterval(86400)
        }
        state.stores[index] = entry
        publish(.stores_updated, entry)
        return .ok(.init(body: .json(entry)))
    }

    func activeJob(for storeId: String) -> Schemas.Job? {
        state.jobs.first { $0.storeId == storeId && ($0.state == .queued || $0.state == .running) }
    }

    public func resupplyNow(_ input: Operations.ResupplyNow.Input) async throws -> Operations.ResupplyNow.Output {
        guard let index = storeIndex(input.path.storeId) else { return .notFound(Self.notFound("store entry")) }
        if let job = activeJob(for: input.path.storeId) {
            if job.waitingReason == .window, let jobIndex = jobIndex(job.id) {
                state.jobs[jobIndex].trigger = .manual
                startQueuedJobs()
                return .accepted(.init(body: .json(state.jobs[jobIndex])))
            }
            return .conflict(Self.conflict(Self.problem(
                "job_already_running", 409, "Already resupplying",
                detail: "\(job.title) already has a \(job.state.rawValue) job.", jobId: job.id)))
        }
        let entry = state.stores[index]
        let job = makeJob(for: entry, kind: entry.bytes == nil ? .stow : .resupply, trigger: .manual)
        enqueue(job)
        return .accepted(.init(body: .json(state.jobs.first { $0.id == job.id } ?? job)))
    }

    public func verifyStoreEntry(_ input: Operations.VerifyStoreEntry.Input) async throws -> Operations.VerifyStoreEntry.Output {
        guard let index = storeIndex(input.path.storeId) else { return .notFound(Self.notFound("store entry")) }
        if let job = activeJob(for: input.path.storeId) {
            return .conflict(Self.conflict(Self.problem(
                "job_already_running", 409, "Busy", detail: "\(job.title) already has a job.", jobId: job.id)))
        }
        let job = makeJob(for: state.stores[index], kind: .verify, trigger: .manual)
        enqueue(job)
        return .accepted(.init(body: .json(state.jobs.first { $0.id == job.id } ?? job)))
    }

    public func getStoreLogbook(_ input: Operations.GetStoreLogbook.Input) async throws -> Operations.GetStoreLogbook.Output {
        guard let index = storeIndex(input.path.storeId) else { return .notFound(Self.notFound("store entry")) }
        let entry = state.stores[index]
        var logbook: [Schemas.LogbookEvent] = state.jobs.filter {
            $0.storeId == entry.id && $0.finishedAt != nil
        }.compactMap { job in
            guard let finished = job.finishedAt,
                  let result = Schemas.LogbookEvent.ResultPayload(rawValue: job.state.rawValue) else { return nil }
            return .init(
                jobId: job.id, kind: job.kind, trigger: job.trigger, result: result,
                changed: job.toVersion != nil && job.toVersion != job.fromVersion, fromVersion: job.fromVersion,
                toVersion: job.toVersion, downloadedBytes: job.progress.bytesDone,
                startedAt: job.startedAt ?? job.createdAt, finishedAt: finished,
                message: job.resultMessage ?? job.error?.value1.detail)
        }
        if let resupplied = entry.lastResuppliedAt {
            for month in 0..<3 {
                let finished = Calendar.current.date(byAdding: .month, value: -month, to: resupplied) ?? resupplied
                if logbook.contains(where: { abs($0.finishedAt.timeIntervalSince(finished)) < 3600 }) { continue }
                logbook.append(.init(
                    jobId: "job_01MOCKHIST\(entry.id.suffix(6))\(month)", kind: month == 2 ? .stow : .resupply,
                    trigger: month == 2 ? .stowPlan : .schedule, result: .succeeded, changed: true,
                    toVersion: Self.releaseVersion(finished), downloadedBytes: Int64(entry.bytes ?? 0),
                    startedAt: finished.addingTimeInterval(-1800), finishedAt: finished))
            }
        }
        logbook.sort { $0.finishedAt > $1.finishedAt }
        return .ok(.init(body: .json(.init(logbook: Array(logbook.prefix(input.query.limit ?? 50))))))
    }

    public func getSchedule(_ input: Operations.GetSchedule.Input) async throws -> Operations.GetSchedule.Output {
        let upcoming: [Schemas.ScheduleOverview.UpcomingPayloadPayload] = state.stores.compactMap { entry in
            guard let next = entry.nextCheckAt, !entry.schedule.paused,
                  let kind = Schemas.ScheduleOverview.UpcomingPayloadPayload.KindPayload(rawValue: entry.schedule.kind.rawValue)
            else { return nil }
            return .init(
                storeId: entry.id, supplyId: entry.supplyId, title: entry.title, nextCheckAt: next, kind: kind,
                window: entry.schedule.window ?? state.settings.downloads.defaultWindow?.value1)
        }.sorted { $0.nextCheckAt < $1.nextCheckAt }
        let limited = input.query.days.map { days in
            upcoming.filter { $0.nextCheckAt < Date().addingTimeInterval(Double(days) * 86400) }
        } ?? upcoming
        return .ok(.init(body: .json(.init(
            upcoming: limited, queuePaused: state.queuePaused,
            waitingForInternet: state.connectivity.state != .online))))
    }
}
