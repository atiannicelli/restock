import Foundation
import Observation
import RestockAPI

/// One storage plan, from request through review to apply. Nothing is downloaded until `apply()` succeeds.
@MainActor
@Observable
public final class PlanModel: Identifiable {
    public enum Phase: Equatable, Sendable {
        case idle
        case resolving
        case ready
        case applying
        case applied
        case failed(String)
    }

    public let id = UUID()
    public let store: RestockStore
    public private(set) var request: Schemas.PlanRequest?
    public private(set) var plan: Schemas.Plan?
    public private(set) var phase: Phase = .idle
    /// Set when the daemon reports the stock list or free space changed under the plan.
    public private(set) var staleReason: String?
    public private(set) var appliedJobs: [Schemas.Job] = []
    /// The last error from accepting a suggestion or applying; the plan itself is still shown.
    public private(set) var actionError: String?

    /// The user chose to stock anyway despite a red fit or an overridable blocker.
    public var overrideChosen = false
    public var acknowledgementInput = ""

    @ObservationIgnored private var pollTask: Task<Void, Never>?

    public init(store: RestockStore) {
        self.store = store
    }

    public var planId: String? { plan?.id }

    // MARK: Lifecycle

    public func create(_ request: Schemas.PlanRequest) async {
        self.request = request
        store.activePlan = self
        phase = .resolving
        staleReason = nil
        actionError = nil
        overrideChosen = false
        acknowledgementInput = ""
        do {
            let plan = try await APIError.unwrap(
                store.api.createPlan(query: .init(wait: 5), body: .json(request))
            ) { try $0.created.body.json }
            receive(plan)
        } catch {
            phase = .failed(RestockStore.describe(error))
        }
    }

    /// Recomputes a stale plan from the same request.
    public func recreate() async {
        guard let request else { return }
        if let old = plan?.id { _ = try? await store.api.discardPlan(path: .init(planId: old)) }
        plan = nil
        await create(request)
    }

    public func receive(_ plan: Schemas.Plan) {
        guard self.plan == nil || self.plan?.id == plan.id else { return }
        let previous = self.plan
        self.plan = plan
        switch plan.status {
        case .resolving:
            phase = .resolving
            pollUntilResolved()
        case .ready:
            if phase != .applying { phase = .ready }
        case .failed:
            phase = .failed(plan.blockers.first?.message ?? "The storage plan couldn't be worked out.")
        case .stale:
            staleReason = staleReason ?? "The stock list or free space changed since this plan was made."
            if phase != .applying { phase = .ready }
        case .applied:
            phase = .applied
        case .discarded:
            phase = .failed("This plan was discarded.")
        }
        if previous?.acknowledgement.text != plan.acknowledgement.text { acknowledgementInput = "" }
    }

    public func markStale(_ reason: String) {
        staleReason = reason
    }

    private func pollUntilResolved() {
        guard pollTask == nil, let id = plan?.id else { return }
        pollTask = Task { [weak self, api = store.api] in
            defer { self?.pollTask = nil }
            while !Task.isCancelled {
                guard let plan = try? await APIError.unwrap(
                    api.getPlan(path: .init(planId: id), query: .init(wait: 20)), { try $0.ok.body.json }
                ) else {
                    try? await Task.sleep(for: .seconds(2))
                    continue
                }
                guard let self, self.plan?.id == id else { return }
                if plan.status == .resolving {
                    self.plan = plan
                    continue
                }
                self.pollTask = nil
                self.receive(plan)
                return
            }
        }
    }

    public func discard() async {
        pollTask?.cancel()
        if let id = plan?.id, phase != .applied {
            _ = try? await store.api.discardPlan(path: .init(planId: id))
        }
        if store.activePlan === self { store.activePlan = nil }
    }

    // MARK: Suggestions

    public func accept(_ suggestion: Schemas.Suggestion) async {
        guard let id = plan?.id else { return }
        actionError = nil
        do {
            let updated = try await APIError.unwrap(
                store.api.acceptSuggestion(path: .init(planId: id, suggestionId: suggestion.id))
            ) { try $0.ok.body.json }
            receive(updated)
        } catch {
            handle(error)
        }
    }

    // MARK: Gate

    /// The plan needs `override` to apply: a red fit or a blocker the user may override.
    public var needsOverride: Bool {
        guard let plan else { return false }
        return plan.fit == .red || plan.blockers.contains { $0.overridable == true }
    }

    /// Blockers that no override can get past.
    public var hardBlockers: [Schemas.PlanIssue] {
        plan?.blockers.filter { $0.overridable != true } ?? []
    }

    public var isBlocked: Bool { needsOverride || !hardBlockers.isEmpty }

    /// Whether to ask for the acknowledgement now. Storage and model reasons only apply once the user overrides.
    public var showsAcknowledgement: Bool {
        guard let ack = plan?.acknowledgement, ack.required else { return false }
        return !needsOverride || overrideChosen
    }

    public var acknowledgementMatches: Bool {
        guard let ack = plan?.acknowledgement, ack.required else { return true }
        return acknowledgementInput.trimmingCharacters(in: .whitespacesAndNewlines) == ack.text
    }

    /// Why Apply is disabled, or `nil` when it isn't.
    public var applyBlockedReason: String? {
        guard let plan else { return "Working out the plan…" }
        if staleReason != nil { return "Things changed since this plan was made. Refresh it to continue." }
        switch phase {
        case .resolving, .idle: return "Still working out sizes…"
        case .applying: return "Starting…"
        case .applied: return "Already applied."
        case .failed(let message): return message
        case .ready: break
        }
        if plan.status != .ready { return "The plan isn't ready." }
        if let blocker = hardBlockers.first { return blocker.message }
        if needsOverride && !overrideChosen { return "This won't fit. Pick a suggestion or choose to stock anyway." }
        if !acknowledgementMatches { return "Type the confirmation to continue." }
        return nil
    }

    public var canApply: Bool { applyBlockedReason == nil }

    // MARK: Apply

    @discardableResult
    public func apply() async -> Bool {
        guard canApply, let plan else { return false }
        phase = .applying
        actionError = nil
        let body = Schemas.ApplyPlanRequest(
            override: needsOverride ? true : nil,
            acknowledgement: plan.acknowledgement.required ? acknowledgementInput.trimmingCharacters(in: .whitespacesAndNewlines) : nil
        )
        do {
            let result = try await APIError.unwrap(
                store.api.applyPlan(path: .init(planId: plan.id), body: .json(body))
            ) { try $0.accepted.body.json }
            self.plan = result.plan
            appliedJobs = result.jobs
            phase = .applied
            await store.refresh()
            return true
        } catch {
            phase = .ready
            handle(error)
            return false
        }
    }

    private func handle(_ error: any Error) {
        if let error = error as? APIError {
            switch error.code {
            case "plan_stale":
                staleReason = error.problem?.detail ?? "The stock list or free space changed since this plan was made."
                return
            case "not_found":
                phase = .failed("This plan has expired. Close it and try again.")
                return
            default: break
            }
        }
        actionError = RestockStore.describe(error)
    }

    // MARK: Presentation helpers

    public var changes: [Schemas.PlannedChange] { plan?.changes ?? [] }

    public func volumeName(_ id: String) -> String {
        plan?.volumes.first { $0.volumeId == id }?.name ?? store.volume(id: id)?.name ?? "Drive"
    }

    public func suggestions(for volumeId: String?) -> [Schemas.Suggestion] {
        plan?.suggestions.filter { volumeId == nil || $0.volumeId == volumeId } ?? []
    }

    /// The total size of a change once stocked, from its resolution.
    public static func storedBytes(_ change: Schemas.PlannedChange) -> Int64? {
        change.resolution.storedBytes
    }

    public var etaText: String? {
        guard let seconds = plan?.totals.estimatedSeconds else { return nil }
        return Format.duration(seconds: seconds)
    }
}
