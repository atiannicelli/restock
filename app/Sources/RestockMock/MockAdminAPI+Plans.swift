import Foundation
import OpenAPIRuntime
import RestockAPI

// MARK: Plans and storage

extension MockAdminAPI {
    func planIndex(_ id: String) -> Int? { state.plans.firstIndex { $0.id == id } }

    func store(_ plan: Schemas.Plan) {
        if let index = planIndex(plan.id) { state.plans[index] = plan } else { state.plans.insert(plan, at: 0) }
        publish(.plan_updated, plan)
    }

    /// Finishes resolving a plan after the configured delay, as restockd does once sizes come back.
    func scheduleResolution(of id: String) {
        let delay = options.resolveDelay
        Task { [weak self] in
            try? await Task.sleep(for: delay)
            await self?.resolve(id)
        }
    }

    func resolve(_ id: String) {
        guard let index = planIndex(id), state.plans[index].status == .resolving else { return }
        let plan = state.plans[index]
        store(planner.plan(id: plan.id, changes: plan.changes, kitId: plan.kitId, createdAt: plan.createdAt, now: Date()))
    }

    func expired(_ plan: Schemas.Plan) -> Bool {
        plan.expiresAt.map { $0 < Date() } ?? false
    }

    func gone(_ detail: String) -> Components.Responses.Gone {
        .init(body: .applicationProblemJson(Self.problem("plan_stale", 410, "Plan out of date", detail: detail)))
    }

    /// The item, variant and drive a change touches, which the planner needs to recompute it.
    func target(of change: Schemas.PlanChange) -> (itemId: String, variant: String, volumeId: String)? {
        let planner = planner
        switch change {
        case .add(let add):
            guard let item = catalog.item(add.itemId) else { return nil }
            let variant = add.variant ?? item.defaultVariant
            guard let volume = add.volumeId ?? planner.defaultVolume(for: item) else { return nil }
            return (item.id, variant, volume)
        case .change(let modify):
            guard let entry = state.stock.first(where: { $0.id == modify.stockId }) else { return nil }
            return (entry.itemId, modify.variant ?? entry.variant, entry.volumeId)
        case .move(let move):
            guard let entry = state.stock.first(where: { $0.id == move.stockId }) else { return nil }
            return (entry.itemId, entry.variant, move.volumeId)
        case .remove(let remove):
            guard let entry = state.stock.first(where: { $0.id == remove.stockId }) else { return nil }
            return (entry.itemId, entry.variant, entry.volumeId)
        }
    }

    func planned(_ change: Schemas.PlanChange, id: String, addedBy: Schemas.PlannedChange.AddedByPayload) -> Schemas.PlannedChange? {
        guard let target = target(of: change), let item = catalog.item(target.itemId) else { return nil }
        return Schemas.PlannedChange(
            changeId: id, change: change, addedBy: addedBy, itemId: item.id, title: item.title,
            category: item.category, variant: target.variant, volumeId: target.volumeId,
            licenceReview: item.licence.review ?? false, resolution: .init(state: .pending))
    }

    public func listPlans(_ input: Operations.ListPlans.Input) async throws -> Operations.ListPlans.Output {
        let plans = state.plans.filter { plan in input.query.status.map { $0 == plan.status } ?? true }
        return .ok(.init(body: .json(.init(plans: Array(plans.prefix(input.query.limit ?? 50))))))
    }

    public func createPlan(_ input: Operations.CreatePlan.Input) async throws -> Operations.CreatePlan.Output {
        guard case .json(let request) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        let now = Date()
        let wait = (input.query.wait ?? 0) > 0 || options.resolveDelay == .zero
        do {
            let plan = try planner.plan(id: newId("pln"), request: request, createdAt: now, now: now, resolving: !wait)
            store(plan)
            if !wait { scheduleResolution(of: plan.id) }
            return .created(.init(body: .json(plan)))
        } catch {
            return .unprocessableContent(Self.invalid(error.pointer, error.message))
        }
    }

    public func getPlan(_ input: Operations.GetPlan.Input) async throws -> Operations.GetPlan.Output {
        guard let index = planIndex(input.path.planId) else { return .notFound(Self.notFound("plan")) }
        return .ok(.init(body: .json(state.plans[index])))
    }

    public func updatePlan(_ input: Operations.UpdatePlan.Input) async throws -> Operations.UpdatePlan.Output {
        guard let index = planIndex(input.path.planId) else { return .notFound(Self.notFound("plan")) }
        let plan = state.plans[index]
        guard [.ready, .stale, .failed, .resolving].contains(plan.status) else {
            return .conflict(Self.conflict(Self.problem(
                "plan_not_ready", 409, "Plan can't change", detail: "This plan was already \(plan.status.rawValue).")))
        }
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        do {
            var updated = try planner.plan(
                id: plan.id, request: .init(changes: body.changes), createdAt: Date(), now: Date())
            updated.kitId = plan.kitId
            store(updated)
            return .ok(.init(body: .json(updated)))
        } catch {
            return .unprocessableContent(Self.invalid(error.pointer, error.message))
        }
    }

    public func discardPlan(_ input: Operations.DiscardPlan.Input) async throws -> Operations.DiscardPlan.Output {
        guard let index = planIndex(input.path.planId) else { return .notFound(Self.notFound("plan")) }
        state.plans[index].status = .discarded
        state.plans[index].updatedAt = Date()
        publish(.plan_updated, state.plans[index])
        return .noContent(.init())
    }

    public func acceptSuggestion(_ input: Operations.AcceptSuggestion.Input) async throws -> Operations.AcceptSuggestion.Output {
        guard let index = planIndex(input.path.planId) else { return .notFound(Self.notFound("plan")) }
        let plan = state.plans[index]
        guard let suggestion = plan.suggestions.first(where: { $0.id == input.path.suggestionId }) else {
            return .notFound(Self.notFound("suggestion"))
        }
        guard plan.status == .ready else {
            return .conflict(Self.conflict(Self.problem(
                "plan_not_ready", 409, "Plan isn't ready", detail: "This plan is \(plan.status.rawValue).")))
        }
        var changes = plan.changes.filter { $0.addedBy != .requires }
        if let replaced = suggestion.replacesChangeId, let position = changes.firstIndex(where: { $0.changeId == replaced }),
           let change = planned(suggestion.change, id: replaced, addedBy: .suggestion) {
            changes[position] = change
        } else if let change = planned(suggestion.change, id: "chg_\(suggestion.id)", addedBy: .suggestion) {
            changes.append(change)
        }
        let updated = planner.plan(id: plan.id, changes: changes, kitId: plan.kitId, createdAt: plan.createdAt, now: Date())
        store(updated)
        return .ok(.init(body: .json(updated)))
    }

    public func applyPlan(_ input: Operations.ApplyPlan.Input) async throws -> Operations.ApplyPlan.Output {
        guard let index = planIndex(input.path.planId) else { return .notFound(Self.notFound("plan")) }
        let plan = state.plans[index]
        if plan.status == .stale { return .gone(gone("The stock list or free space changed since this plan was made. Refresh it.")) }
        if expired(plan) { return .gone(gone("This plan is more than a day old. Refresh it.")) }
        guard plan.status == .ready else {
            return .conflict(Self.conflict(Self.problem(
                "plan_not_ready", 409, "Plan isn't ready", detail: "This plan is \(plan.status.rawValue).")))
        }
        var request = Schemas.ApplyPlanRequest()
        if case .json(let body)? = input.body { request = body }
        let override = request.override ?? false
        let hard = plan.blockers.filter { $0.overridable != true }
        if let blocker = hard.first {
            return .conflict(Self.conflict(Self.problem("plan_blocked", 409, "Plan is blocked", detail: blocker.message)))
        }
        if (plan.fit == .red || !plan.blockers.isEmpty) && !override {
            return .conflict(Self.conflict(Self.problem(
                "plan_blocked", 409, "Plan doesn't fit",
                detail: "Accept a suggestion, or apply with override to stock anyway.")))
        }
        if plan.acknowledgement.required && request.acknowledgement != plan.acknowledgement.text {
            return .unprocessableContent(.init(body: .applicationProblemJson(Self.problem(
                "acknowledgement_required", 422, "Acknowledgement required",
                detail: "Type \"\(plan.acknowledgement.text)\" to confirm.",
                errors: [("/acknowledgement", "Must equal the plan's acknowledgement text.")]))))
        }

        let now = Date()
        var jobs: [Schemas.Job] = []
        for change in plan.changes {
            switch change.change {
            case .add(let add):
                guard let item = catalog.item(add.itemId) else { continue }
                let schedule = add.schedule.map { Self.effective($0, source: .user, paused: false) }
                    ?? Self.effective(item.schedule, source: .catalog, paused: false)
                let entry = Schemas.StockEntry(
                    id: newId("stk"), itemId: item.id, title: item.title, category: item.category,
                    variant: change.variant, params: add.params ?? .init(), volumeId: change.volumeId,
                    schedule: schedule, state: .pending, freshness: .unknown, retired: false, served: false,
                    licenceReview: change.licenceReview, addedAt: now)
                state.stock.append(entry)
                publish(.stock_updated, entry)
                jobs.append(makeJob(for: entry, kind: .stock, trigger: .plan, planId: plan.id))
            case .change(let modify):
                guard let stock = stockIndex(modify.stockId) else { continue }
                if let variant = modify.variant { state.stock[stock].variant = variant }
                if let params = modify.params { state.stock[stock].params = params }
                publish(.stock_updated, state.stock[stock])
                jobs.append(makeJob(for: state.stock[stock], kind: .restock, trigger: .plan, planId: plan.id))
            case .move(let move):
                guard let stock = stockIndex(move.stockId) else { continue }
                state.stock[stock].volumeId = move.volumeId
                publish(.stock_updated, state.stock[stock])
                jobs.append(makeJob(for: state.stock[stock], kind: .move, trigger: .plan, planId: plan.id))
            case .remove(let remove):
                guard let stock = stockIndex(remove.stockId) else { continue }
                if let job = activeJob(for: remove.stockId), let jobIndex = jobIndex(job.id) {
                    state.jobs[jobIndex].state = .cancelled
                    state.jobs[jobIndex].finishedAt = now
                    publish(.job_state, state.jobs[jobIndex])
                }
                state.stock.remove(at: stock)
                publish(.stock_removed, Schemas.StockRemovedEvent.Value2Payload.DataPayload(stockId: remove.stockId))
            }
        }
        for job in jobs { enqueue(job) }
        refreshVolumes()
        state.plans[index].status = .applied
        state.plans[index].updatedAt = now
        state.plans[index].jobIds = jobs.map(\.id)
        publish(.plan_updated, state.plans[index])
        markPlansStale(.stockChanged, except: plan.id)
        if state.system.setupCompletedAt == nil {
            state.system.setupCompletedAt = now
            state.settings.setupCompletedAt = now
        }
        let started = jobs.compactMap { job in state.jobs.first { $0.id == job.id } }
        return .accepted(.init(body: .json(.init(plan: state.plans[index], jobs: started))))
    }

    public func getStorage(_ input: Operations.GetStorage.Input) async throws -> Operations.GetStorage.Output {
        let plan = planner.plan(id: "pln_current", changes: [], kitId: nil, createdAt: Date(), now: Date())
        let usage: [Schemas.VolumeUsage] = state.volumes.filter(\.adopted).compactMap { volume in
            let planned = plan.volumes.first { $0.volumeId == volume.id }
            return Schemas.VolumeUsage(
                volumeId: volume.id, name: volume.name,
                state: Schemas.VolumeUsage.StatePayload(rawValue: volume.state.rawValue) ?? .online,
                capacityBytes: volume.capacityBytes, freeBytes: volume.freeBytes,
                restockUsedBytes: volume.restockUsedBytes, reserveBytes: volume.reserveBytes,
                peakBytes: planned?.peakBytes ?? volume.restockUsedBytes,
                headroomBytes: planned?.headroomBytes ?? (volume.freeBytes - volume.reserveBytes),
                fit: planned?.fit ?? .green, byCategory: planned?.byCategory ?? [])
        }
        return .ok(.init(body: .json(.init(
            volumes: usage,
            totals: .init(
                capacityBytes: usage.reduce(0) { $0 + $1.capacityBytes },
                freeBytes: usage.reduce(0) { $0 + $1.freeBytes },
                restockUsedBytes: usage.reduce(0) { $0 + $1.restockUsedBytes })))))
    }

    public func getStorageTrend(_ input: Operations.GetStorageTrend.Input) async throws -> Operations.GetStorageTrend.Output {
        let days = input.query.days ?? 90
        let formatter = DateFormatter()
        formatter.dateFormat = "yyyy-MM-dd"
        formatter.timeZone = TimeZone(identifier: "UTC")
        var points: [Schemas.StorageTrendPoint] = []
        for volume in state.volumes where volume.adopted && (input.query.volumeId ?? volume.id) == volume.id {
            for day in stride(from: days - 1, through: 0, by: -1) {
                let grown = Double(days - day) / Double(days)
                let used = Int64(Double(volume.restockUsedBytes) * (0.55 + 0.45 * grown))
                points.append(.init(
                    date: formatter.string(from: Date().addingTimeInterval(-Double(day) * 86400)),
                    volumeId: volume.id, restockUsedBytes: used,
                    freeBytes: volume.freeBytes + (volume.restockUsedBytes - used)))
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
            if let stock = query.stockId, job.stockId != stock { return false }
            if let item = query.itemId, job.itemId != item { return false }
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
        if let stock = stockIndex(job.stockId) {
            var entry = state.stock[stock]
            entry.currentJobId = nil
            entry.waitingReason = nil
            entry.state = entry.bytes == nil ? .pending : .ready
            entry.lastResult = .skipped
            state.stock[stock] = entry
            publish(.stock_updated, entry)
        }
        startQueuedJobs()
        publishQueue()
        return .accepted(.init(body: .json(job)))
    }

    public func getJobLog(_ input: Operations.GetJobLog.Input) async throws -> Operations.GetJobLog.Output {
        guard let index = jobIndex(input.path.jobId) else { return .notFound(Self.notFound("job")) }
        let job = state.jobs[index]
        let stamp = ISO8601DateFormatter()
        var lines = ["\(stamp.string(from: job.createdAt)) queued \(job.kind.rawValue) of \(job.itemId) (\(job.trigger.rawValue))"]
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
