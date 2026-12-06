import Foundation
import OpenAPIRuntime
import RestockAPI

// MARK: Catalog

extension MockAdminAPI {
    func status(of item: Schemas.Schema) -> Schemas.CatalogItemStatus {
        let reason: Schemas.CatalogItemStatus.UnavailableReasonPayload? =
            if item.phase != .mvp { .laterPhase }
            else if item.credentials != nil && !credentials.contains(item.id) { .credentialsRequired }
            else { nil }
        var modelFit: [Schemas.CatalogItemStatus.ModelFitPayloadPayload]?
        if item.model != nil {
            let budget = MockPlanner.modelBudget(
                memoryBytes: state.system.host.memoryBytes, gpuWorkingSetBytes: state.system.host.gpuWorkingSetBytes)
            modelFit = item.variants.compactMap { variant in
                variant.ramBytes.map {
                    .init(variant: variant.id, ramBytes: Int64($0), fit: MockPlanner.modelFit(ramBytes: Int64($0), budget: budget))
                }
            }
        }
        return Schemas.CatalogItemStatus(
            available: reason == nil, unavailableReason: reason,
            stockIds: state.stock.filter { $0.itemId == item.id }.map(\.id), retired: false,
            credentialsSet: item.credentials == nil ? nil : credentials.contains(item.id), modelFit: modelFit)
    }

    func summary(of item: Schemas.Schema) -> Schemas.CatalogItemSummary {
        Schemas.CatalogItemSummary(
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

    func kit(_ definition: MockCatalog.KitDefinition) -> Schemas.Kit {
        var approx: Int64 = 0
        var needsRegion = false
        let items: [Schemas.Kit.ItemsPayloadPayload] = definition.items.map { entry in
            if let item = catalog.item(entry.item),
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
        return Schemas.Kit(
            id: definition.id, title: definition.title, summary: definition.summary,
            description: definition.description, phase: definition.phase, driveBytes: definition.driveBytes,
            targetBytes: definition.targetBytes, approxBytes: approx, needsParams: needsRegion ? ["region"] : nil,
            items: items)
    }

    public func getCatalog(_ input: Operations.GetCatalog.Input) async throws -> Operations.GetCatalog.Output {
        .ok(.init(body: .json(catalogInfo)))
    }

    public func syncCatalog(_ input: Operations.SyncCatalog.Input) async throws -> Operations.SyncCatalog.Output {
        let now = Date()
        catalogInfo.lastSyncAt = now
        catalogInfo.nextSyncAt = now.addingTimeInterval(24 * 3600)
        guard state.connectivity.state == .online else {
            let problem = Self.problem("offline", 503, "Offline", detail: "The Mac is offline, so the catalog can't be checked.")
            catalogInfo.lastSyncResult = .failed
            catalogInfo.lastSyncError = problem
            return .ok(.init(body: .json(.init(result: .failed, catalog: catalogInfo, error: .init(value1: problem)))))
        }
        catalogInfo.lastSyncResult = .notModified
        catalogInfo.lastSyncError = nil
        return .ok(.init(body: .json(.init(result: .notModified, catalog: catalogInfo))))
    }

    public func listCategories(_ input: Operations.ListCategories.Input) async throws -> Operations.ListCategories.Output {
        let categories = Schemas.CatalogCategory.allCases.map { category in
            let titles = MockCatalog.categoryTitles[category] ?? (category.rawValue.capitalized, "")
            return Schemas.CategoryInfo(
                id: category, title: titles.0, description: titles.1,
                itemCount: catalog.items.filter { $0.category == category && $0.hidden != true }.count)
        }
        return .ok(.init(body: .json(.init(categories: categories))))
    }

    public func listCatalogItems(_ input: Operations.ListCatalogItems.Input) async throws -> Operations.ListCatalogItems.Output {
        let query = input.query
        let text = query.q?.lowercased()
        let items = catalog.items.filter { item in
            if query.includeHidden != true && item.hidden == true { return false }
            if let category = query.category, item.category != category { return false }
            if let phase = query.phase, item.phase.rawValue != phase.rawValue { return false }
            if let stocked = query.stocked, state.stock.contains(where: { $0.itemId == item.id }) != stocked { return false }
            if let text, !text.isEmpty {
                let haystack = ([item.id, item.title, item.summary, item.publisher ?? ""] + (item.tags ?? []))
                    .joined(separator: " ").lowercased()
                if !haystack.contains(text) { return false }
            }
            return true
        }
        return .ok(.init(body: .json(.init(items: items.map(summary(of:))))))
    }

    public func getCatalogItem(_ input: Operations.GetCatalogItem.Input) async throws -> Operations.GetCatalogItem.Output {
        guard let item = catalog.item(input.path.itemId) else { return .notFound(Self.notFound("catalog item")) }
        return .ok(.init(body: .json(.init(item: item, custom: false, status: status(of: item)))))
    }

    public func resolveCatalogItem(_ input: Operations.ResolveCatalogItem.Input) async throws -> Operations.ResolveCatalogItem.Output {
        guard let item = catalog.item(input.path.itemId) else { return .notFound(Self.notFound("catalog item")) }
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
        let planner = planner
        return .ok(.init(body: .json(Schemas.SizeResolution(
            itemId: item.id, variant: variant.id, version: Self.releaseVersion(Date()),
            downloadBytes: Int64(variant.approxBytes), storedBytes: planner.stored(item, variant),
            transientBytes: planner.transient(item, variant),
            accuracy: item.size.accuracy == .exact ? .exact : .estimate, fallback: false,
            ramBytes: variant.ramBytes.map(Int64.init), resolvedAt: Date()))))
    }

    public func setItemCredentials(_ input: Operations.SetItemCredentials.Input) async throws -> Operations.SetItemCredentials.Output {
        guard let item = catalog.item(input.path.itemId) else { return .notFound(Self.notFound("catalog item")) }
        guard item.credentials != nil else {
            return .unprocessableContent(Self.invalid("", "\(item.title) doesn't need credentials."))
        }
        credentials.insert(item.id)
        return .noContent(.init())
    }

    public func deleteItemCredentials(_ input: Operations.DeleteItemCredentials.Input) async throws -> Operations.DeleteItemCredentials.Output {
        guard catalog.item(input.path.itemId) != nil else { return .notFound(Self.notFound("catalog item")) }
        credentials.remove(input.path.itemId)
        return .noContent(.init())
    }

    public func listKits(_ input: Operations.ListKits.Input) async throws -> Operations.ListKits.Output {
        .ok(.init(body: .json(.init(kits: catalog.kits.map(kit)))))
    }

    public func getKit(_ input: Operations.GetKit.Input) async throws -> Operations.GetKit.Output {
        guard let definition = catalog.kits.first(where: { $0.id == input.path.kitId }) else {
            return .notFound(Self.notFound("kit"))
        }
        return .ok(.init(body: .json(kit(definition))))
    }

    public func listCustomItems(_ input: Operations.ListCustomItems.Input) async throws -> Operations.ListCustomItems.Output {
        .ok(.init(body: .json(.init(items: []))))
    }

    public func createCustomItem(_ input: Operations.CreateCustomItem.Input) async throws -> Operations.CreateCustomItem.Output {
        let (status, payload) = Self.notImplemented("custom items")
        return .undocumented(statusCode: status, payload)
    }

    public func replaceCustomItem(_ input: Operations.ReplaceCustomItem.Input) async throws -> Operations.ReplaceCustomItem.Output {
        .notFound(Self.notFound("custom item"))
    }

    public func deleteCustomItem(_ input: Operations.DeleteCustomItem.Input) async throws -> Operations.DeleteCustomItem.Output {
        .notFound(Self.notFound("custom item"))
    }

    static let regions: [Schemas.RegionEntry] = [
        .init(id: "us", name: "United States", subtype: .country, country: "US", bbox: [-125.0, 24.4, -66.9, 49.4]),
        .init(id: "us-ca", name: "California", subtype: .region, country: "US", parentName: "United States", bbox: [-124.5, 32.5, -114.1, 42.0]),
        .init(id: "us-or", name: "Oregon", subtype: .region, country: "US", parentName: "United States", bbox: [-124.6, 41.9, -116.5, 46.3]),
        .init(id: "us-wa", name: "Washington", subtype: .region, country: "US", parentName: "United States", bbox: [-124.8, 45.5, -116.9, 49.0]),
        .init(id: "us-ny", name: "New York", subtype: .region, country: "US", parentName: "United States", bbox: [-79.8, 40.5, -71.8, 45.0]),
        .init(id: "us-tx", name: "Texas", subtype: .region, country: "US", parentName: "United States", bbox: [-106.6, 25.8, -93.5, 36.5]),
        .init(id: "ca", name: "Canada", subtype: .country, country: "CA", bbox: [-141.0, 41.7, -52.6, 83.1]),
        .init(id: "gb", name: "United Kingdom", subtype: .country, country: "GB", bbox: [-8.6, 49.9, 1.8, 60.9]),
        .init(id: "de", name: "Germany", subtype: .country, country: "DE", bbox: [5.9, 47.3, 15.0, 55.1]),
        .init(id: "fr", name: "France", subtype: .country, country: "FR", bbox: [-5.1, 41.3, 9.6, 51.1]),
        .init(id: "jp", name: "Japan", subtype: .country, country: "JP", bbox: [122.9, 24.0, 153.99, 45.6]),
        .init(id: "au", name: "Australia", subtype: .country, country: "AU", bbox: [112.9, -43.7, 153.7, -10.6]),
        .init(id: "nz", name: "New Zealand", subtype: .country, country: "NZ", bbox: [166.4, -47.3, 178.6, -34.4]),
    ]

    public func listRegions(_ input: Operations.ListRegions.Input) async throws -> Operations.ListRegions.Output {
        let query = input.query
        let text = query.q?.lowercased() ?? ""
        let regions = Self.regions.filter { region in
            if let country = query.country, region.country.caseInsensitiveCompare(country) != .orderedSame { return false }
            if let subtype = query.subtype, region.subtype.rawValue != subtype.rawValue { return false }
            return text.isEmpty || region.name.lowercased().contains(text)
        }
        return .ok(.init(body: .json(.init(regions: Array(regions.prefix(query.limit ?? 50))))))
    }
}

// MARK: Stock

extension MockAdminAPI {
    public func listStock(_ input: Operations.ListStock.Input) async throws -> Operations.ListStock.Output {
        let query = input.query
        let entries = state.stock.filter { entry in
            if let wanted = query.state, entry.state != wanted { return false }
            if let volume = query.volumeId, entry.volumeId != volume { return false }
            if let category = query.category, entry.category != category { return false }
            return true
        }
        let bytes = entries.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
        return .ok(.init(body: .json(.init(entries: entries, totals: .init(count: entries.count, bytes: bytes)))))
    }

    public func getStockEntry(_ input: Operations.GetStockEntry.Input) async throws -> Operations.GetStockEntry.Output {
        guard let index = stockIndex(input.path.stockId) else { return .notFound(Self.notFound("stock entry")) }
        return .ok(.init(body: .json(state.stock[index])))
    }

    static func effective(_ schedule: Schemas.CatalogSchedule, source: Schemas.EffectiveSchedule.SourcePayload, paused: Bool) -> Schemas.EffectiveSchedule {
        Schemas.EffectiveSchedule(
            kind: Schemas.EffectiveSchedule.KindPayload(rawValue: schedule.kind.rawValue) ?? .manual,
            checkEvery: schedule.checkEvery, every: schedule.every,
            window: schedule.window.map { .init(start: $0.start, end: $0.end) }, source: source, paused: paused)
    }

    public func updateStockEntry(_ input: Operations.UpdateStockEntry.Input) async throws -> Operations.UpdateStockEntry.Output {
        guard let index = stockIndex(input.path.stockId) else { return .notFound(Self.notFound("stock entry")) }
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        var entry = state.stock[index]
        let paused = patch.paused ?? entry.schedule.paused
        switch patch.schedule {
        case .case1(let schedule):
            let value = schedule.value1
            if value.kind == .interval && value.every == nil {
                return .unprocessableContent(Self.invalid("/schedule/every", "An interval schedule needs `every`."))
            }
            if value.kind == .onRelease && value.checkEvery == nil {
                return .unprocessableContent(Self.invalid("/schedule/check_every", "An on-release schedule needs `check_every`."))
            }
            entry.schedule = Self.effective(value, source: .user, paused: paused)
        case .ExplicitNull:
            if let item = catalog.item(entry.itemId) {
                entry.schedule = Self.effective(item.schedule, source: .catalog, paused: paused)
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
        state.stock[index] = entry
        publish(.stock_updated, entry)
        return .ok(.init(body: .json(entry)))
    }

    func activeJob(for stockId: String) -> Schemas.Job? {
        state.jobs.first { $0.stockId == stockId && ($0.state == .queued || $0.state == .running) }
    }

    public func restockNow(_ input: Operations.RestockNow.Input) async throws -> Operations.RestockNow.Output {
        guard let index = stockIndex(input.path.stockId) else { return .notFound(Self.notFound("stock entry")) }
        if let job = activeJob(for: input.path.stockId) {
            if job.waitingReason == .window, let jobIndex = jobIndex(job.id) {
                state.jobs[jobIndex].trigger = .manual
                startQueuedJobs()
                return .accepted(.init(body: .json(state.jobs[jobIndex])))
            }
            return .conflict(Self.conflict(Self.problem(
                "job_already_running", 409, "Already restocking",
                detail: "\(job.title) already has a \(job.state.rawValue) job.", jobId: job.id)))
        }
        let entry = state.stock[index]
        let job = makeJob(for: entry, kind: entry.bytes == nil ? .stock : .restock, trigger: .manual)
        enqueue(job)
        return .accepted(.init(body: .json(state.jobs.first { $0.id == job.id } ?? job)))
    }

    public func verifyStockEntry(_ input: Operations.VerifyStockEntry.Input) async throws -> Operations.VerifyStockEntry.Output {
        guard let index = stockIndex(input.path.stockId) else { return .notFound(Self.notFound("stock entry")) }
        if let job = activeJob(for: input.path.stockId) {
            return .conflict(Self.conflict(Self.problem(
                "job_already_running", 409, "Busy", detail: "\(job.title) already has a job.", jobId: job.id)))
        }
        let job = makeJob(for: state.stock[index], kind: .verify, trigger: .manual)
        enqueue(job)
        return .accepted(.init(body: .json(state.jobs.first { $0.id == job.id } ?? job)))
    }

    public func getStockHistory(_ input: Operations.GetStockHistory.Input) async throws -> Operations.GetStockHistory.Output {
        guard let index = stockIndex(input.path.stockId) else { return .notFound(Self.notFound("stock entry")) }
        let entry = state.stock[index]
        var history: [Schemas.HistoryEvent] = state.jobs.filter {
            $0.stockId == entry.id && $0.finishedAt != nil
        }.compactMap { job in
            guard let finished = job.finishedAt,
                  let result = Schemas.HistoryEvent.ResultPayload(rawValue: job.state.rawValue) else { return nil }
            return .init(
                jobId: job.id, kind: job.kind, trigger: job.trigger, result: result,
                changed: job.toVersion != nil && job.toVersion != job.fromVersion, fromVersion: job.fromVersion,
                toVersion: job.toVersion, downloadedBytes: job.progress.bytesDone,
                startedAt: job.startedAt ?? job.createdAt, finishedAt: finished,
                message: job.resultMessage ?? job.error?.detail)
        }
        if let restocked = entry.lastRestockedAt {
            for month in 0..<3 {
                let finished = Calendar.current.date(byAdding: .month, value: -month, to: restocked) ?? restocked
                if history.contains(where: { abs($0.finishedAt.timeIntervalSince(finished)) < 3600 }) { continue }
                history.append(.init(
                    jobId: "job_01MOCKHIST\(entry.id.suffix(6))\(month)", kind: month == 2 ? .stock : .restock,
                    trigger: month == 2 ? .plan : .schedule, result: .succeeded, changed: true,
                    toVersion: Self.releaseVersion(finished), downloadedBytes: Int64(entry.bytes ?? 0),
                    startedAt: finished.addingTimeInterval(-1800), finishedAt: finished))
            }
        }
        history.sort { $0.finishedAt > $1.finishedAt }
        return .ok(.init(body: .json(.init(history: Array(history.prefix(input.query.limit ?? 50))))))
    }

    public func getSchedule(_ input: Operations.GetSchedule.Input) async throws -> Operations.GetSchedule.Output {
        let upcoming: [Schemas.ScheduleOverview.UpcomingPayloadPayload] = state.stock.compactMap { entry in
            guard let next = entry.nextCheckAt, !entry.schedule.paused,
                  let kind = Schemas.ScheduleOverview.UpcomingPayloadPayload.KindPayload(rawValue: entry.schedule.kind.rawValue)
            else { return nil }
            return .init(
                stockId: entry.id, itemId: entry.itemId, title: entry.title, nextCheckAt: next, kind: kind,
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
