import Foundation
import HTTPTypes
import OpenAPIRuntime
import HarborAPI

/// An in-memory harbord that implements the admin API from fixtures, for developing and testing the app without
/// the daemon. It runs jobs, resolves stow plans, toggles sharing and walks the offline drill.
public actor MockAdminAPI: APIProtocol {
    public struct Options: Sendable {
        /// How often running jobs advance. `nil` freezes the scenario, which tests and screenshots rely on.
        public var tick: Duration?
        /// Multiplies download rates so long jobs finish while you watch.
        public var speed: Double
        /// How long a new stow plan stays `resolving` when the client doesn't pass `wait`.
        public var resolveDelay: Duration

        public init(tick: Duration? = .seconds(1), speed: Double = 1, resolveDelay: Duration = .milliseconds(1500)) {
            self.tick = tick
            self.speed = speed
            self.resolveDelay = resolveDelay
        }

        public static let frozen = Options(tick: nil, resolveDelay: .zero)
    }

    public internal(set) var state: MockState
    public let manifest: MockManifest
    public nonisolated let events: EventHub
    let options: Options
    var manifestInfo: Schemas.ManifestInfo
    var aiSettings: Schemas.AiSettings
    var credentials: Set<String> = []
    var media = MockMedia()
    var photos = MockPhotos()
    /// Free plus SnugHarbor-used bytes per dock, so free space follows what Snug Harbor stores.
    var available: [String: Int64] = [:]
    var counter = 0
    var ticker: Task<Void, Never>?

    public init(
        manifest: MockManifest, state: MockState, events: EventHub = EventHub(), options: Options = Options()
    ) {
        self.manifest = manifest
        self.state = state
        self.events = events
        self.options = options
        let now = Date()
        manifestInfo = Schemas.ManifestInfo(
            version: manifest.version, builtAt: manifest.builtAt, commit: manifest.commit, source: .synced,
            lastSyncAt: now.addingTimeInterval(-3 * 3600), lastSyncResult: .notModified,
            nextSyncAt: now.addingTimeInterval(21 * 3600), itemCount: manifest.supplies.count,
            loadoutCount: manifest.loadouts.count)
        let chat = state.stores.first { manifest.supply($0.supplyId)?.model?.roles.contains(.ask) == true }
        aiSettings = Schemas.AiSettings(
            chatModel: chat.map { .init(value1: $0.id) }, keepAlive: "5m", maxToolRounds: 6, maxQueue: 8,
            allowUploads: true, uploadMaxBytes: 50_000_000, uploadsPerSession: 5, sessionRetentionDays: 30)
        self.state.system.manifestVersion = manifest.version
        var available: [String: Int64] = [:]
        for dock in state.docks {
            let used = state.stores.filter { $0.dockId == dock.id }.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            available[dock.id] = dock.freeBytes + used
        }
        self.available = available
        self.state.docks = Self.refreshed(self.state, manifest: manifest, available: available)
    }

    /// The bundled scenario: a configured server mid-resupply, or a first run with `fresh`.
    public static func fixture(fresh: Bool = false, options: Options = Options()) throws -> MockAdminAPI {
        MockAdminAPI(
            manifest: try MockManifest.bundled(), state: try MockFixtures.state(fresh: fresh), options: options)
    }

    public func start() {
        guard ticker == nil, let tick = options.tick else { return }
        ticker = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: tick)
                await self?.advance(seconds: Double(tick.components.seconds) + Double(tick.components.attoseconds) / 1e18)
            }
        }
    }

    public func stop() {
        ticker?.cancel()
        ticker = nil
        events.finishAll()
    }

    /// Serves the mock on a Unix socket until the task is cancelled.
    public static func serve(socketPath: String, fresh: Bool = false, options: Options = Options()) async throws {
        let api = try fixture(fresh: fresh, options: options)
        let server = try UnixSocketServer(path: socketPath)
        try api.registerHandlers(on: server, serverURL: URL(string: "/v1")!, configuration: AdminAPI.configuration)
        try await server.start()
        await api.start()
        defer { server.stop() }
        while !Task.isCancelled {
            try? await Task.sleep(for: .seconds(3600))
        }
        await api.stop()
    }

    /// Starts serving in the background and returns once the socket accepts connections. For tests and snapshots.
    public static func launch(socketPath: String, fresh: Bool = false, options: Options = .frozen) async throws
        -> (api: MockAdminAPI, server: UnixSocketServer)
    {
        let api = try fixture(fresh: fresh, options: options)
        let server = try UnixSocketServer(path: socketPath)
        try api.registerHandlers(on: server, serverURL: URL(string: "/v1")!, configuration: AdminAPI.configuration)
        try await server.start()
        await api.start()
        return (api, server)
    }

    // MARK: Helpers

    var stowPlanner: MockStowPlanner { MockStowPlanner(manifest: manifest, state: state) }

    func newId(_ prefix: String) -> String {
        counter += 1
        let alphabet = Array("0123456789ABCDEFGHJKMNPQRSTVWXYZ")
        var value = UInt64(Date().timeIntervalSince1970 * 1000) << 16 | UInt64(counter & 0xFFFF)
        var text = ""
        for _ in 0..<16 {
            text.insert(alphabet[Int(value & 31)], at: text.startIndex)
            value >>= 5
        }
        return "\(prefix)_01MOCK\(text)"
    }

    static func problem(
        _ code: String, _ status: Int, _ title: String, detail: String? = nil,
        errors: [(String, String)]? = nil, jobId: String? = nil, runId: String? = nil
    ) -> Schemas.Problem {
        Schemas.Problem(
            _type: "urn:snug-harbor:problem:\(code)", title: title, status: status, detail: detail, code: code,
            errors: errors?.map { .init(pointer: $0.0, message: $0.1) }, jobId: jobId, runId: runId)
    }

    static func notFound(_ what: String) -> Components.Responses.NotFound {
        .init(body: .applicationProblemJson(problem("not_found", 404, "Not found", detail: "No such \(what).")))
    }

    static func conflict(_ problem: Schemas.Problem) -> Components.Responses.Conflict {
        .init(body: .applicationProblemJson(problem))
    }

    static func invalid(_ pointer: String, _ message: String) -> Components.Responses.InvalidParams {
        .init(body: .applicationProblemJson(
            problem("invalid_params", 422, "Invalid parameters", detail: message, errors: [(pointer, message)])))
    }

    static func undocumented(_ problem: Schemas.Problem) -> (Int, UndocumentedPayload) {
        let data = (try? MockFixtures.encoder.encode(problem)) ?? Data()
        return (problem.status, UndocumentedPayload(
            headerFields: [.contentType: "application/problem+json"], body: HTTPBody(data)))
    }

    static func notImplemented(_ what: String) -> (Int, UndocumentedPayload) {
        undocumented(problem(
            "not_implemented", 501, "Not implemented", detail: "The mock daemon doesn't implement \(what)."))
    }

    static func text(_ lines: [String]) -> HTTPBody {
        HTTPBody(lines.joined(separator: "\n") + "\n")
    }

    func publish(_ type: Schemas.EventType, _ data: some Encodable) {
        events.publish(type.rawValue, data)
    }

    func storeIndex(_ id: String) -> Int? { state.stores.firstIndex { $0.id == id } }
    func jobIndex(_ id: String) -> Int? { state.jobs.firstIndex { $0.id == id } }

    /// Recomputes the derived dock fields from the store list.
    func refreshDocks() {
        state.docks = Self.refreshed(state, manifest: manifest, available: available)
    }

    static func refreshed(_ state: MockState, manifest: MockManifest, available: [String: Int64]) -> [Schemas.Dock] {
        let stowPlanner = MockStowPlanner(manifest: manifest, state: state)
        var docks = state.docks
        for index in docks.indices {
            let id = docks[index].id
            let entries = state.stores.filter { $0.dockId == id }
            let used = entries.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            docks[index].entryCount = entries.count
            docks[index].storesUsedBytes = used
            if let available = available[id] { docks[index].freeBytes = max(0, available - used) }
            docks[index].reserveBytes = stowPlanner.reserve(for: docks[index])
        }
        return docks
    }

    /// Ready stow plans no longer describe the disk once the store list or free space moves.
    func markStowPlansStale(_ reason: Schemas.StowPlanStaleEvent.Value2Payload.DataPayload.ReasonPayload, except: String? = nil) {
        for index in state.stowPlans.indices where state.stowPlans[index].status == .ready && state.stowPlans[index].id != except {
            state.stowPlans[index].status = .stale
            state.stowPlans[index].updatedAt = Date()
            publish(.stowPlan_stale, Schemas.StowPlanStaleEvent.Value2Payload.DataPayload(
                stowPlanId: state.stowPlans[index].id, reason: reason))
        }
    }

    func raise(
        _ code: Schemas.Alert.CodePayload, _ severity: Schemas.Alert.SeverityPayload, _ title: String,
        _ message: String, subject: Schemas.Subject = .init()
    ) {
        let now = Date()
        let alert = Schemas.Alert(
            id: newId("alr"), code: code, severity: severity, title: title, message: message, state: .open,
            createdAt: now, lastSeenAt: now, count: 1, subject: subject)
        state.alerts.insert(alert, at: 0)
        publish(.alert, alert)
    }

    // MARK: Jobs

    static func phases(for kind: Schemas.JobKind, item: Schemas.Schema?) -> [Schemas.JobPhase] {
        switch kind {
        case .stow, .resupply:
            let builds = (item?.size.workRatio ?? 0) > 0
            return [.check, .stowPlan, .download, .verify] + (builds ? [.build] : []) + [.activate, .health, .cleanup]
        case .verify: return [.verify]
        case .move: return [.stowPlan, .verify, .activate, .cleanup]
        case .remove: return [.cleanup]
        }
    }

    func makeJob(
        for entry: Schemas.StoreEntry, kind: Schemas.JobKind, trigger: Schemas.JobTrigger, stowPlanId: String? = nil
    ) -> Schemas.Job {
        let item = manifest.supply(entry.supplyId)
        let variant = item?.variants.first { $0.id == entry.variant }
        let total: Int? = switch kind {
        case .stow, .resupply: variant?.approxBytes
        case .verify, .move: entry.bytes
        case .remove: nil
        }
        return Schemas.Job(
            id: newId("job"), storeId: entry.id, supplyId: entry.supplyId, title: entry.title, kind: kind,
            trigger: trigger, state: .queued,
            phases: Self.phases(for: kind, item: item).map { .init(phase: $0, state: .pending) },
            progress: .init(bytesDone: 0, bytesTotal: total), fromVersion: entry.version, stowPlanId: stowPlanId,
            createdAt: Date())
    }

    func enqueue(_ job: Schemas.Job) {
        state.jobs.insert(job, at: 0)
        if let index = storeIndex(job.storeId) {
            state.stores[index].currentJobId = job.id
            state.stores[index].waitingReason = state.queuePaused ? .queuePaused : .concurrency
            publish(.stores_updated, state.stores[index])
        }
        publish(.job_state, state.jobs[0])
        startQueuedJobs()
        publishQueue()
    }

    var queue: Schemas.Queue {
        Schemas.Queue(
            paused: state.queuePaused,
            running: state.jobs.filter { $0.state == .running },
            queued: state.jobs.filter { $0.state == .queued }.reversed(),
            limits: .init(
                largeDownloads: ._1, smallDownloads: state.settings.downloads.maxSmallDownloads, builds: ._1,
                largeThresholdBytes: 4_000_000_000))
    }

    func publishQueue() {
        publish(.queue_state, queue)
    }

    func isLarge(_ job: Schemas.Job) -> Bool {
        (job.progress.bytesTotal ?? 0) >= 4_000_000_000
    }

    /// Starts queued jobs oldest first while download slots are free and the Mac is online.
    func startQueuedJobs() {
        let online = state.connectivity.state == .online
        var large = state.jobs.filter { $0.state == .running && isLarge($0) }.count
        var small = state.jobs.filter { $0.state == .running && !isLarge($0) }.count
        for index in state.jobs.indices.reversed() where state.jobs[index].state == .queued {
            let job = state.jobs[index]
            let reason: Schemas.WaitingReason?
            if state.queuePaused {
                reason = .queuePaused
            } else if job.waitingReason == .window && job.trigger != .manual {
                reason = .window
            } else if !online && (job.kind == .stow || job.kind == .resupply) {
                reason = .offline
            } else if isLarge(job) ? large >= 1 : small >= state.settings.downloads.maxSmallDownloads {
                reason = .concurrency
            } else {
                reason = nil
            }
            if let reason {
                if job.waitingReason != reason {
                    state.jobs[index].waitingReason = reason
                    if let stores = storeIndex(job.storeId) { state.stores[stores].waitingReason = reason }
                }
                continue
            }
            if isLarge(job) { large += 1 } else { small += 1 }
            let now = Date()
            state.jobs[index].state = .running
            state.jobs[index].waitingReason = nil
            state.jobs[index].startedAt = now
            state.jobs[index].attempt = (job.attempt ?? 0) + 1
            if let first = state.jobs[index].phases.indices.first {
                state.jobs[index].phases[first].state = .running
                state.jobs[index].phases[first].startedAt = now
                state.jobs[index].phase = .init(value1: state.jobs[index].phases[first].phase)
            }
            if let stores = storeIndex(job.storeId) {
                state.stores[stores].waitingReason = nil
                state.stores[stores].currentJobId = job.id
                switch job.kind {
                case .stow: state.stores[stores].state = .stowing
                case .resupply, .move: state.stores[stores].state = state.stores[stores].bytes == nil ? .stowing : .updating
                case .remove: state.stores[stores].state = .removing
                case .verify: break
                }
                publish(.stores_updated, state.stores[stores])
            }
            publish(.job_state, state.jobs[index])
        }
    }

    /// Moves every running job forward by `seconds` of simulated time.
    public func advance(seconds: Double) {
        guard !state.queuePaused else { return }
        let running = state.jobs.indices.filter { state.jobs[$0].state == .running }
        let share = max(1, running.filter { state.jobs[$0].phase?.value1 == .download }.count)
        for index in running {
            step(index, seconds: seconds, rate: Int(Double(state.bandwidthBps) * options.speed) / share)
        }
        startQueuedJobs()
    }

    func step(_ index: Int, seconds: Double, rate: Int) {
        let now = Date()
        guard let current = state.jobs[index].phases.firstIndex(where: { $0.state == .running }) else {
            finish(index, at: now)
            return
        }
        let phase = state.jobs[index].phases[current].phase
        if phase == .download, let total = state.jobs[index].progress.bytesTotal {
            var progress = state.jobs[index].progress
            progress.bytesDone = min(Int64(total), progress.bytesDone + Int64(Double(rate) * seconds))
            progress.fraction = Double(progress.bytesDone) / Double(max(total, 1))
            progress.rateBps = rate
            progress.etaSeconds = rate > 0 ? Int((Int64(total) - progress.bytesDone) / Int64(rate)) : nil
            state.jobs[index].progress = progress
            publish(.job_progress, Schemas.JobProgressEvent.Value2Payload.DataPayload(
                jobId: state.jobs[index].id, storeId: state.jobs[index].storeId, phase: phase, progress: progress))
            if progress.bytesDone < Int64(total) { return }
        }
        state.jobs[index].phases[current].state = .done
        state.jobs[index].phases[current].finishedAt = now
        if current + 1 < state.jobs[index].phases.count {
            state.jobs[index].phases[current + 1].state = .running
            state.jobs[index].phases[current + 1].startedAt = now
            let next = state.jobs[index].phases[current + 1].phase
            state.jobs[index].phase = .init(value1: next)
            state.jobs[index].progress.message = Self.message(for: next, title: state.jobs[index].title)
            publish(.job_state, state.jobs[index])
        } else {
            finish(index, at: now)
        }
    }

    static func message(for phase: Schemas.JobPhase, title: String) -> String {
        switch phase {
        case .check: "Checking for a new release"
        case .stowPlan: "Checking free space"
        case .download: "Downloading \(title)"
        case .verify: "Verifying checksums"
        case .build: "Building the search index"
        case .activate: "Switching to the new version"
        case .health: "Checking the service answers"
        case .cleanup: "Removing the previous version"
        }
    }

    func finish(_ index: Int, at now: Date) {
        var job = state.jobs[index]
        job.state = .succeeded
        job.phase = nil
        job.finishedAt = now
        job.progress.fraction = 1
        job.progress.etaSeconds = nil
        job.progress.rateBps = nil
        job.progress.message = nil
        let version = Self.releaseVersion(now)
        if job.kind == .stow || job.kind == .resupply { job.toVersion = version }
        job.resultMessage = switch job.kind {
        case .stow: "Stowed \(version)."
        case .resupply: "Updated to \(version)."
        case .verify: "Every file matches its checksum."
        case .move: "Moved."
        case .remove: "Removed."
        }
        state.jobs[index] = job
        publish(.job_state, job)

        guard let stores = storeIndex(job.storeId) else { return }
        let dockId = state.stores[stores].dockId
        if job.kind == .remove {
            state.stores.remove(at: stores)
            publish(.stores_removed, Schemas.StoreRemovedEvent.Value2Payload.DataPayload(storeId: job.storeId))
        } else {
            var entry = state.stores[stores]
            entry.state = .ready
            entry.currentJobId = nil
            entry.waitingReason = nil
            entry.lastCheckedAt = now
            entry.lastResult = .succeeded
            entry.lastError = nil
            entry.freshness = .fresh
            if job.kind == .stow || job.kind == .resupply {
                entry.version = version
                entry.lastResuppliedAt = now
                entry.bytes = Int(stowPlanner.stored(entry.withBytes(nil)))
                entry.served = true
                entry.portalPath = entry.portalPath ?? "/library/\(entry.supplyId)"
            }
            entry.nextCheckAt = now.addingTimeInterval(7 * 86400)
            state.stores[stores] = entry
            publish(.stores_updated, entry)
        }
        refreshDocks()
        if let dock = state.docks.first(where: { $0.id == dockId }) { publish(.dock_changed, dock) }
        markStowPlansStale(.storeChanged)
        publishQueue()
    }

    static func releaseVersion(_ date: Date) -> String {
        let components = Calendar(identifier: .gregorian).dateComponents(in: TimeZone(identifier: "UTC")!, from: date)
        return String(format: "%04d-%02d", components.year ?? 2026, components.month ?? 1)
    }
}

extension Schemas.StoreEntry {
    func withBytes(_ bytes: Int?) -> Self {
        var copy = self
        copy.bytes = bytes
        copy.state = .stowing
        return copy
    }
}
