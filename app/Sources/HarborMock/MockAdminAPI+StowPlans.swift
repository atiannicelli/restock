import Foundation
import OpenAPIRuntime
import HarborAPI

// MARK: Stow plans and storage

extension MockAdminAPI {
    func stowPlanIndex(_ id: String) -> Int? { state.stowPlans.firstIndex { $0.id == id } }

    func store(_ stowPlan: Schemas.StowPlan) {
        if let index = stowPlanIndex(stowPlan.id) { state.stowPlans[index] = stowPlan } else { state.stowPlans.insert(stowPlan, at: 0) }
        publish(.stowPlan_updated, stowPlan)
    }

    /// Finishes resolving a stow plan after the configured delay, as harbord does once sizes come back.
    func scheduleResolution(of id: String) {
        let delay = options.resolveDelay
        Task { [weak self] in
            try? await Task.sleep(for: delay)
            await self?.resolve(id)
        }
    }

    func resolve(_ id: String) {
        guard let index = stowPlanIndex(id), state.stowPlans[index].status == .resolving else { return }
        let stowPlan = state.stowPlans[index]
        store(stowPlanner.stowPlan(id: stowPlan.id, changes: stowPlan.changes, loadoutId: stowPlan.loadoutId, createdAt: stowPlan.createdAt, now: Date()))
    }

    func expired(_ stowPlan: Schemas.StowPlan) -> Bool {
        stowPlan.expiresAt.map { $0 < Date() } ?? false
    }

    func gone(_ detail: String) -> Components.Responses.Gone {
        .init(body: .applicationProblemJson(Self.problem("stow_plan_stale", 410, "Stow plan out of date", detail: detail)))
    }

    /// The item, variant and drive a change touches, which the stow planner needs to recompute it.
    func target(of change: Schemas.StowPlanChange) -> (supplyId: String, variant: String, dockId: String)? {
        let stowPlanner = stowPlanner
        switch change {
        case .add(let add):
            guard let item = manifest.supply(add.supplyId) else { return nil }
            let variant = add.variant ?? item.defaultVariant
            guard let dock = add.dockId ?? stowPlanner.defaultDock(for: item) else { return nil }
            return (item.id, variant, dock)
        case .change(let modify):
            guard let entry = state.stores.first(where: { $0.id == modify.storeId }) else { return nil }
            return (entry.supplyId, modify.variant ?? entry.variant, entry.dockId)
        case .move(let move):
            guard let entry = state.stores.first(where: { $0.id == move.storeId }) else { return nil }
            return (entry.supplyId, entry.variant, move.dockId)
        case .remove(let remove):
            guard let entry = state.stores.first(where: { $0.id == remove.storeId }) else { return nil }
            return (entry.supplyId, entry.variant, entry.dockId)
        }
    }

    func planned(_ change: Schemas.StowPlanChange, id: String, addedBy: Schemas.PlannedChange.AddedByPayload) -> Schemas.PlannedChange? {
        guard let target = target(of: change), let item = manifest.supply(target.supplyId) else { return nil }
        return Schemas.PlannedChange(
            changeId: id, change: change, addedBy: addedBy, supplyId: item.id, title: item.title,
            category: item.category, variant: target.variant, dockId: target.dockId,
            licenceReview: item.licence.review ?? false, resolution: .init(state: .pending))
    }

    public func listStowPlans(_ input: Operations.ListStowPlans.Input) async throws -> Operations.ListStowPlans.Output {
        let stowPlans = state.stowPlans.filter { stowPlan in input.query.status.map { $0 == stowPlan.status } ?? true }
        return .ok(.init(body: .json(.init(stowPlans: Array(stowPlans.prefix(input.query.limit ?? 50))))))
    }

    public func createStowPlan(_ input: Operations.CreateStowPlan.Input) async throws -> Operations.CreateStowPlan.Output {
        guard case .json(let request) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        let now = Date()
        let wait = (input.query.wait ?? 0) > 0 || options.resolveDelay == .zero
        do {
            let stowPlan = try stowPlanner.stowPlan(id: newId("pln"), request: request, createdAt: now, now: now, resolving: !wait)
            store(stowPlan)
            if !wait { scheduleResolution(of: stowPlan.id) }
            return .created(.init(body: .json(stowPlan)))
        } catch {
            return .unprocessableContent(Self.invalid(error.pointer, error.message))
        }
    }

    public func getStowPlan(_ input: Operations.GetStowPlan.Input) async throws -> Operations.GetStowPlan.Output {
        guard let index = stowPlanIndex(input.path.stowPlanId) else { return .notFound(Self.notFound("stow_plan")) }
        return .ok(.init(body: .json(state.stowPlans[index])))
    }

    public func updateStowPlan(_ input: Operations.UpdateStowPlan.Input) async throws -> Operations.UpdateStowPlan.Output {
        guard let index = stowPlanIndex(input.path.stowPlanId) else { return .notFound(Self.notFound("stow_plan")) }
        let stowPlan = state.stowPlans[index]
        guard [.ready, .stale, .failed, .resolving].contains(stowPlan.status) else {
            return .conflict(Self.conflict(Self.problem(
                "stow_plan_not_ready", 409, "Stow plan can't change", detail: "This stow plan was already \(stowPlan.status.rawValue).")))
        }
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        do {
            var updated = try stowPlanner.stowPlan(
                id: stowPlan.id, request: .init(changes: body.changes), createdAt: Date(), now: Date())
            updated.loadoutId = stowPlan.loadoutId
            store(updated)
            return .ok(.init(body: .json(updated)))
        } catch {
            return .unprocessableContent(Self.invalid(error.pointer, error.message))
        }
    }

    public func discardStowPlan(_ input: Operations.DiscardStowPlan.Input) async throws -> Operations.DiscardStowPlan.Output {
        guard let index = stowPlanIndex(input.path.stowPlanId) else { return .notFound(Self.notFound("stow_plan")) }
        state.stowPlans[index].status = .discarded
        state.stowPlans[index].updatedAt = Date()
        publish(.stowPlan_updated, state.stowPlans[index])
        return .noContent(.init())
    }

    public func acceptSuggestion(_ input: Operations.AcceptSuggestion.Input) async throws -> Operations.AcceptSuggestion.Output {
        guard let index = stowPlanIndex(input.path.stowPlanId) else { return .notFound(Self.notFound("stow_plan")) }
        let stowPlan = state.stowPlans[index]
        guard let suggestion = stowPlan.suggestions.first(where: { $0.id == input.path.suggestionId }) else {
            return .notFound(Self.notFound("suggestion"))
        }
        guard stowPlan.status == .ready else {
            return .conflict(Self.conflict(Self.problem(
                "stow_plan_not_ready", 409, "Stow plan isn't ready", detail: "This stow plan is \(stowPlan.status.rawValue).")))
        }
        var changes = stowPlan.changes.filter { $0.addedBy != .requires }
        if let replaced = suggestion.replacesChangeId, let position = changes.firstIndex(where: { $0.changeId == replaced }),
           let change = planned(suggestion.change, id: replaced, addedBy: .suggestion) {
            changes[position] = change
        } else if let change = planned(suggestion.change, id: "chg_\(suggestion.id)", addedBy: .suggestion) {
            changes.append(change)
        }
        let updated = stowPlanner.stowPlan(id: stowPlan.id, changes: changes, loadoutId: stowPlan.loadoutId, createdAt: stowPlan.createdAt, now: Date())
        store(updated)
        return .ok(.init(body: .json(updated)))
    }

    public func applyStowPlan(_ input: Operations.ApplyStowPlan.Input) async throws -> Operations.ApplyStowPlan.Output {
        guard let index = stowPlanIndex(input.path.stowPlanId) else { return .notFound(Self.notFound("stow_plan")) }
        let stowPlan = state.stowPlans[index]
        if stowPlan.status == .stale { return .gone(gone("The store list or free space changed since this stow plan was made. Refresh it.")) }
        if expired(stowPlan) { return .gone(gone("This stow plan is more than a day old. Refresh it.")) }
        guard stowPlan.status == .ready else {
            return .conflict(Self.conflict(Self.problem(
                "stow_plan_not_ready", 409, "Stow plan isn't ready", detail: "This stow plan is \(stowPlan.status.rawValue).")))
        }
        var request = Schemas.ApplyStowPlanRequest()
        if case .json(let body)? = input.body { request = body }
        let override = request.override ?? false
        let hard = stowPlan.blockers.filter { $0.overridable != true }
        if let blocker = hard.first {
            return .conflict(Self.conflict(Self.problem("stow_plan_blocked", 409, "Stow plan is blocked", detail: blocker.message)))
        }
        if (stowPlan.fit == .red || !stowPlan.blockers.isEmpty) && !override {
            return .conflict(Self.conflict(Self.problem(
                "stow_plan_blocked", 409, "Stow plan doesn't fit",
                detail: "Accept a suggestion, or apply with override to stow anyway.")))
        }
        if stowPlan.acknowledgement.required && request.acknowledgement != stowPlan.acknowledgement.text {
            return .unprocessableContent(.init(body: .applicationProblemJson(Self.problem(
                "acknowledgement_required", 422, "Acknowledgement required",
                detail: "Type \"\(stowPlan.acknowledgement.text)\" to confirm.",
                errors: [("/acknowledgement", "Must equal the stow plan's acknowledgement text.")]))))
        }

        let now = Date()
        var jobs: [Schemas.Job] = []
        for change in stowPlan.changes {
            switch change.change {
            case .add(let add):
                guard let item = manifest.supply(add.supplyId) else { continue }
                let schedule = add.schedule.map { Self.effective($0, source: .user, paused: false) }
                    ?? Self.effective(item.schedule, source: .manifest, paused: false)
                let entry = Schemas.StoreEntry(
                    id: newId("stk"), supplyId: item.id, title: item.title, category: item.category,
                    variant: change.variant, params: add.params ?? .init(), dockId: change.dockId,
                    schedule: schedule, state: .pending, freshness: .unknown, retired: false, served: false,
                    licenceReview: change.licenceReview, addedAt: now)
                state.stores.append(entry)
                publish(.stores_updated, entry)
                jobs.append(makeJob(for: entry, kind: .stow, trigger: .stowPlan, stowPlanId: stowPlan.id))
            case .change(let modify):
                guard let stores = storeIndex(modify.storeId) else { continue }
                if let variant = modify.variant { state.stores[stores].variant = variant }
                if let params = modify.params { state.stores[stores].params = params }
                publish(.stores_updated, state.stores[stores])
                jobs.append(makeJob(for: state.stores[stores], kind: .resupply, trigger: .stowPlan, stowPlanId: stowPlan.id))
            case .move(let move):
                guard let stores = storeIndex(move.storeId) else { continue }
                state.stores[stores].dockId = move.dockId
                publish(.stores_updated, state.stores[stores])
                jobs.append(makeJob(for: state.stores[stores], kind: .move, trigger: .stowPlan, stowPlanId: stowPlan.id))
            case .remove(let remove):
                guard let stores = storeIndex(remove.storeId) else { continue }
                if let job = activeJob(for: remove.storeId), let jobIndex = jobIndex(job.id) {
                    state.jobs[jobIndex].state = .cancelled
                    state.jobs[jobIndex].finishedAt = now
                    publish(.job_state, state.jobs[jobIndex])
                }
                state.stores.remove(at: stores)
                publish(.stores_removed, Schemas.StoreRemovedEvent.Value2Payload.DataPayload(storeId: remove.storeId))
            }
        }
        for job in jobs { enqueue(job) }
        refreshDocks()
        state.stowPlans[index].status = .applied
        state.stowPlans[index].updatedAt = now
        state.stowPlans[index].jobIds = jobs.map(\.id)
        publish(.stowPlan_updated, state.stowPlans[index])
        markStowPlansStale(.storeChanged, except: stowPlan.id)
        if state.system.setupCompletedAt == nil {
            state.system.setupCompletedAt = now
            state.settings.setupCompletedAt = now
        }
        let started = jobs.compactMap { job in state.jobs.first { $0.id == job.id } }
        return .accepted(.init(body: .json(.init(stowPlan: state.stowPlans[index], jobs: started))))
    }

    public func getStorage(_ input: Operations.GetStorage.Input) async throws -> Operations.GetStorage.Output {
        let stowPlan = stowPlanner.stowPlan(id: "pln_current", changes: [], loadoutId: nil, createdAt: Date(), now: Date())
        let usage: [Schemas.DockUsage] = state.docks.filter(\.adopted).compactMap { dock in
            let planned = stowPlan.docks.first { $0.dockId == dock.id }
            return Schemas.DockUsage(
                dockId: dock.id, name: dock.name,
                state: Schemas.DockUsage.StatePayload(rawValue: dock.state.rawValue) ?? .online,
                capacityBytes: dock.capacityBytes, freeBytes: dock.freeBytes,
                storesUsedBytes: dock.storesUsedBytes, reserveBytes: dock.reserveBytes,
                peakBytes: planned?.peakBytes ?? dock.storesUsedBytes,
                headroomBytes: planned?.headroomBytes ?? (dock.freeBytes - dock.reserveBytes),
                fit: planned?.fit ?? .green, byCategory: planned?.byCategory ?? [])
        }
        return .ok(.init(body: .json(.init(
            docks: usage,
            totals: .init(
                capacityBytes: usage.reduce(0) { $0 + $1.capacityBytes },
                freeBytes: usage.reduce(0) { $0 + $1.freeBytes },
                storesUsedBytes: usage.reduce(0) { $0 + $1.storesUsedBytes })))))
    }

    public func getStorageTrend(_ input: Operations.GetStorageTrend.Input) async throws -> Operations.GetStorageTrend.Output {
        let days = input.query.days ?? 90
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.timeZone = TimeZone(identifier: "UTC")
        var points: [Schemas.StorageTrendPoint] = []
        for dock in state.docks where dock.adopted && (input.query.dockId ?? dock.id) == dock.id {
            for day in stride(from: days - 1, through: 0, by: -1) {
                let grown = Double(days - day) / Double(days)
                let used = Int64(Double(dock.storesUsedBytes) * (0.55 + 0.45 * grown))
                points.append(.init(
                    date: formatter.string(from: Date().addingTimeInterval(-Double(day) * 86400)),
                    dockId: dock.id, storesUsedBytes: used,
                    freeBytes: dock.freeBytes + (dock.storesUsedBytes - used)))
            }
        }
        return .ok(.init(body: .json(.init(points: points))))
    }
}

// MARK: Jobs and queue

extension MockAdminAPI {
    public func listJobs(_ input: Operations.ListJobs.Input) async throws -> Operations.ListJobs.Output {
        let query = input.query
        let jobs = state.jobs.filter { job in
            if let states = query.state, !states.contains(job.state) { return false }
            if let stores = query.storeId, job.storeId != stores { return false }
            if let item = query.supplyId, job.supplyId != item { return false }
            return true
        }
        return .ok(.init(body: .json(.init(jobs: Array(jobs.prefix(query.limit ?? 50))))))
    }

    public func getJob(_ input: Operations.GetJob.Input) async throws -> Operations.GetJob.Output {
        guard let index = jobIndex(input.path.jobId) else { return .notFound(Self.notFound("job")) }
        return .ok(.init(body: .json(state.jobs[index])))
    }

    public func cancelJob(_ input: Operations.CancelJob.Input) async throws -> Operations.CancelJob.Output {
        guard let index = jobIndex(input.path.jobId) else { return .notFound(Self.notFound("job")) }
        guard state.jobs[index].state == .queued || state.jobs[index].state == .running else {
            return .conflict(Self.conflict(Self.problem(
                "job_finished", 409, "Job already finished", detail: "This job is \(state.jobs[index].state.rawValue).")))
        }
        let now = Date()
        state.jobs[index].state = .cancelled
        state.jobs[index].finishedAt = now
        state.jobs[index].phase = nil
        state.jobs[index].waitingReason = nil
        for phase in state.jobs[index].phases.indices where state.jobs[index].phases[phase].state != .done {
            state.jobs[index].phases[phase].state = .skipped
        }
        let job = state.jobs[index]
        publish(.job_state, job)
        if let stores = storeIndex(job.storeId) {
            var entry = state.stores[stores]
            entry.currentJobId = nil
            entry.waitingReason = nil
            entry.state = entry.bytes == nil ? .pending : .ready
            entry.lastResult = .skipped
            state.stores[stores] = entry
            publish(.stores_updated, entry)
        }
        startQueuedJobs()
        publishQueue()
        return .accepted(.init(body: .json(job)))
    }

    public func getJobLog(_ input: Operations.GetJobLog.Input) async throws -> Operations.GetJobLog.Output {
        guard let index = jobIndex(input.path.jobId) else { return .notFound(Self.notFound("job")) }
        let job = state.jobs[index]
        let stamp = ISO8601DateFormatter()
        var lines = ["\(stamp.string(from: job.createdAt)) queued \(job.kind.rawValue) of \(job.supplyId) (\(job.trigger.rawValue))"]
        for phase in job.phases where phase.state != .pending {
            let at = phase.startedAt.map(stamp.string(from:)) ?? ""
            lines.append("\(at) \(phase.phase.rawValue): \(phase.state.rawValue)")
        }
        if let error = job.error?.value1 { lines.append("error: \(error.title): \(error.detail ?? "")") }
        if let message = job.resultMessage { lines.append(message) }
        return .ok(.init(body: .plainText(Self.text(lines.suffix(input.query.tail ?? 500)))))
    }

    public func getQueue(_ input: Operations.GetQueue.Input) async throws -> Operations.GetQueue.Output {
        .ok(.init(body: .json(queue)))
    }

    public func pauseQueue(_ input: Operations.PauseQueue.Input) async throws -> Operations.PauseQueue.Output {
        state.queuePaused = true
        startQueuedJobs()
        publishQueue()
        return .ok(.init(body: .json(queue)))
    }

    public func resumeQueue(_ input: Operations.ResumeQueue.Input) async throws -> Operations.ResumeQueue.Output {
        state.queuePaused = false
        startQueuedJobs()
        publishQueue()
        return .ok(.init(body: .json(queue)))
    }

    public func streamEvents(_ input: Operations.StreamEvents.Input) async throws -> Operations.StreamEvents.Output {
        let types = input.query.types.map { Set($0.map(\.rawValue)) }
        return .ok(.init(body: .textEventStream(events.body(types: types, lastEventID: input.headers.lastEventID))))
    }
}
