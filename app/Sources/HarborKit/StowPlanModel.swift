import Foundation
import Observation
import HarborAPI

/// One stow plan, from request through review to apply. Nothing is downloaded until `apply()` succeeds.
@MainActor
@Observable
public final class StowPlanModel: Identifiable {
    public enum Phase: Equatable, Sendable {
        case idle
        case resolving
        case ready
        case applying
        case applied
        case failed(String)
    }

    public let id = UUID()
    public let store: HarborStore
    public private(set) var request: Schemas.StowPlanRequest?
    public private(set) var stowPlan: Schemas.StowPlan?
    public private(set) var phase: Phase = .idle
    /// Set when the daemon reports the store list or free space changed under the stow plan.
    public private(set) var staleReason: String?
    public private(set) var appliedJobs: [Schemas.Job] = []
    /// The last error from accepting a suggestion or applying; the stow plan itself is still shown.
    public private(set) var actionError: String?

    /// The user chose to stow anyway despite a red fit or an overridable blocker.
    public var overrideChosen = false
    public var acknowledgementInput = ""

    @ObservationIgnored private var pollTask: Task<Void, Never>?

    public init(store: HarborStore) {
        self.store = store
    }

    public var stowPlanId: String? { stowPlan?.id }

    // MARK: Lifecycle

    public func create(_ request: Schemas.StowPlanRequest) async {
        self.request = request
        store.activeStowPlan = self
        phase = .resolving
        staleReason = nil
        actionError = nil
        overrideChosen = false
        acknowledgementInput = ""
        do {
            let stowPlan = try await APIError.unwrap(
                store.api.createStowPlan(query: .init(wait: 5), body: .json(request))
            ) { try $0.created.body.json }
            receive(stowPlan)
        } catch {
            phase = .failed(HarborStore.describe(error))
        }
    }

    /// Recomputes a stale stow plan from the same request.
    public func recreate() async {
        guard let request else { return }
        if let old = stowPlan?.id { _ = try? await store.api.discardStowPlan(path: .init(stowPlanId: old)) }
        stowPlan = nil
        await create(request)
    }

    public func receive(_ stowPlan: Schemas.StowPlan) {
        guard self.stowPlan == nil || self.stowPlan?.id == stowPlan.id else { return }
        let previous = self.stowPlan
        self.stowPlan = stowPlan
        switch stowPlan.status {
        case .resolving:
            phase = .resolving
            pollUntilResolved()
        case .ready:
            if phase != .applying { phase = .ready }
        case .failed:
            phase = .failed(stowPlan.blockers.first?.message ?? "The stow plan couldn't be worked out.")
        case .stale:
            staleReason = staleReason ?? "The store list or free space changed since this stow plan was made."
            if phase != .applying { phase = .ready }
        case .applied:
            phase = .applied
        case .discarded:
            phase = .failed("This stow plan was discarded.")
        }
        if previous?.acknowledgement.text != stowPlan.acknowledgement.text { acknowledgementInput = "" }
    }

    public func markStale(_ reason: String) {
        staleReason = reason
    }

    private func pollUntilResolved() {
        guard pollTask == nil, let id = stowPlan?.id else { return }
        pollTask = Task { [weak self, api = store.api] in
            defer { self?.pollTask = nil }
            while !Task.isCancelled {
                guard let stowPlan = try? await APIError.unwrap(
                    api.getStowPlan(path: .init(stowPlanId: id), query: .init(wait: 20)), { try $0.ok.body.json }
                ) else {
                    try? await Task.sleep(for: .seconds(2))
                    continue
                }
                guard let self, self.stowPlan?.id == id else { return }
                if stowPlan.status == .resolving {
                    self.stowPlan = stowPlan
                    continue
                }
                self.pollTask = nil
                self.receive(stowPlan)
                return
            }
        }
    }

    public func discard() async {
        pollTask?.cancel()
        if let id = stowPlan?.id, phase != .applied {
            _ = try? await store.api.discardStowPlan(path: .init(stowPlanId: id))
        }
        if store.activeStowPlan === self { store.activeStowPlan = nil }
    }

    // MARK: Suggestions

    public func accept(_ suggestion: Schemas.Suggestion) async {
        guard let id = stowPlan?.id else { return }
        actionError = nil
        do {
            let updated = try await APIError.unwrap(
                store.api.acceptSuggestion(path: .init(stowPlanId: id, suggestionId: suggestion.id))
            ) { try $0.ok.body.json }
            receive(updated)
        } catch {
            handle(error)
        }
    }

    // MARK: Gate

    /// The stow plan needs `override` to apply: a red fit or a blocker the user may override.
    public var needsOverride: Bool {
        guard let stowPlan else { return false }
        return stowPlan.fit == .red || stowPlan.blockers.contains { $0.overridable == true }
    }

    /// Blockers that no override can get past.
    public var hardBlockers: [Schemas.StowPlanIssue] {
        stowPlan?.blockers.filter { $0.overridable != true } ?? []
    }

    public var isBlocked: Bool { needsOverride || !hardBlockers.isEmpty }

    /// Whether to ask for the acknowledgement now. Storage and model reasons only apply once the user overrides.
    public var showsAcknowledgement: Bool {
        guard let ack = stowPlan?.acknowledgement, ack.required else { return false }
        return !needsOverride || overrideChosen
    }

    public var acknowledgementMatches: Bool {
        guard let ack = stowPlan?.acknowledgement, ack.required else { return true }
        return acknowledgementInput.trimmingCharacters(in: .whitespacesAndNewlines) == ack.text
    }

    /// Why Apply is disabled, or `nil` when it isn't.
    public var applyBlockedReason: String? {
        guard let stowPlan else { return "Working out the stow plan…" }
        if staleReason != nil { return "Things changed since this stow plan was made. Refresh it to continue." }
        switch phase {
        case .resolving, .idle: return "Still working out sizes…"
        case .applying: return "Starting…"
        case .applied: return "Already applied."
        case .failed(let message): return message
        case .ready: break
        }
        if stowPlan.status != .ready { return "The stow plan isn't ready." }
        if let blocker = hardBlockers.first { return blocker.message }
        if needsOverride && !overrideChosen { return "This won't fit. Pick a suggestion or choose to stow anyway." }
        if !acknowledgementMatches { return "Type the confirmation to continue." }
        return nil
    }

    public var canApply: Bool { applyBlockedReason == nil }

    // MARK: Apply

    @discardableResult
    public func apply() async -> Bool {
        guard canApply, let stowPlan else { return false }
        phase = .applying
        actionError = nil
        let body = Schemas.ApplyStowPlanRequest(
            override: needsOverride ? true : nil,
            acknowledgement: stowPlan.acknowledgement.required ? acknowledgementInput.trimmingCharacters(in: .whitespacesAndNewlines) : nil
        )
        do {
            let result = try await APIError.unwrap(
                store.api.applyStowPlan(path: .init(stowPlanId: stowPlan.id), body: .json(body))
            ) { try $0.accepted.body.json }
            self.stowPlan = result.stowPlan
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
            case "stow_plan_stale":
                staleReason = error.problem?.detail ?? "The store list or free space changed since this stow plan was made."
                return
            case "not_found":
                phase = .failed("This stow plan has expired. Close it and try again.")
                return
            default: break
            }
        }
        actionError = HarborStore.describe(error)
    }

    // MARK: Presentation helpers

    public var changes: [Schemas.PlannedChange] { stowPlan?.changes ?? [] }

    public func volumeName(_ id: String) -> String {
        stowPlan?.docks.first { $0.dockId == id }?.name ?? store.dock(id: id)?.name ?? "Drive"
    }

    public func suggestions(for dockId: String?) -> [Schemas.Suggestion] {
        stowPlan?.suggestions.filter { dockId == nil || $0.dockId == dockId } ?? []
    }

    /// The total size of a change once stowed, from its resolution.
    public static func storedBytes(_ change: Schemas.PlannedChange) -> Int64? {
        change.resolution.storedBytes
    }

    public var etaText: String? {
        guard let seconds = stowPlan?.totals.estimatedSeconds else { return nil }
        return Format.duration(seconds: seconds)
    }
}
