import Foundation
import HTTPTypes
import OpenAPIRuntime
import HarborAPI

/// An in-memory harbord that implements the admin API from fixtures, for developing and testing the app without
/// the daemon. It runs jobs, resolves plans, toggles sharing and walks the offline drill.
public actor MockAdminAPI: APIProtocol {
    public struct Options: Sendable {
        /// How often running jobs advance. `nil` freezes the scenario, which tests and screenshots rely on.
        public var tick: Duration?
        /// Multiplies download rates so long jobs finish while you watch.
        public var speed: Double
        /// How long a new plan stays `resolving` when the client doesn't pass `wait`.
        public var resolveDelay: Duration

        public init(tick: Duration? = .seconds(1), speed: Double = 1, resolveDelay: Duration = .milliseconds(1500)) {
            self.tick = tick
            self.speed = speed
            self.resolveDelay = resolveDelay
        }

        public static let frozen = Options(tick: nil, resolveDelay: .zero)
    }

    public internal(set) var state: MockState
    public let catalog: MockCatalog
    public nonisolated let events: EventHub
    let options: Options
    var catalogInfo: Schemas.CatalogInfo
    var aiSettings: Schemas.AiSettings
    var credentials: Set<String> = []
    var media = MockMedia()
    var photos = MockPhotos()
    /// Free plus SnugHarbor-used bytes per volume, so free space follows what Snug Harbor stores.
    var available: [String: Int64] = [:]
    var counter = 0
    var ticker: Task<Void, Never>?

    public init(
        catalog: MockCatalog, state: MockState, events: EventHub = EventHub(), options: Options = Options()
    ) {
        self.catalog = catalog
        self.state = state
        self.events = events
        self.options = options
        let now = Date()
        catalogInfo = Schemas.CatalogInfo(
            version: catalog.version, builtAt: catalog.builtAt, commit: catalog.commit, source: .synced,
            lastSyncAt: now.addingTimeInterval(-3 * 3600), lastSyncResult: .notModified,
            nextSyncAt: now.addingTimeInterval(21 * 3600), itemCount: catalog.items.count,
            kitCount: catalog.kits.count)
        let chat = state.stock.first { catalog.item($0.itemId)?.model?.roles.contains(.ask) == true }
        aiSettings = Schemas.AiSettings(
            chatModel: chat.map { .init(value1: $0.id) }, keepAlive: "5m", maxToolRounds: 6, maxQueue: 8,
            allowUploads: true, uploadMaxBytes: 50_000_000, uploadsPerSession: 5, sessionRetentionDays: 30)
        self.state.system.catalogVersion = catalog.version
        var available: [String: Int64] = [:]
        for volume in state.volumes {
            let used = state.stock.filter { $0.volumeId == volume.id }.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            available[volume.id] = volume.freeBytes + used
        }
        self.available = available
        self.state.volumes = Self.refreshed(self.state, catalog: catalog, available: available)
    }

    /// The bundled scenario: a configured server mid-restock, or a first run with `fresh`.
    public static func fixture(fresh: Bool = false, options: Options = Options()) throws -> MockAdminAPI {
        MockAdminAPI(
            catalog: try MockCatalog.bundled(), state: try MockFixtures.state(fresh: fresh), options: options)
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

    var planner: MockPlanner { MockPlanner(catalog: catalog, state: state) }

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

    func stockIndex(_ id: String) -> Int? { state.stock.firstIndex { $0.id == id } }
    func jobIndex(_ id: String) -> Int? { state.jobs.firstIndex { $0.id == id } }

    /// Recomputes the derived volume fields from the stock list.
    func refreshVolumes() {
        state.volumes = Self.refreshed(state, catalog: catalog, available: available)
    }

    static func refreshed(_ state: MockState, catalog: MockCatalog, available: [String: Int64]) -> [Schemas.Volume] {
        let planner = MockPlanner(catalog: catalog, state: state)
        var volumes = state.volumes
        for index in volumes.indices {
            let id = volumes[index].id
            let entries = state.stock.filter { $0.volumeId == id }
            let used = entries.reduce(Int64(0)) { $0 + Int64($1.bytes ?? 0) }
            volumes[index].entryCount = entries.count
            volumes[index].restockUsedBytes = used
            if let available = available[id] { volumes[index].freeBytes = max(0, available - used) }
            volumes[index].reserveBytes = planner.reserve(for: volumes[index])
        }
        return volumes
    }

    /// Ready plans no longer describe the disk once the stock list or free space moves.
    func markPlansStale(_ reason: Schemas.PlanStaleEvent.Value2Payload.DataPayload.ReasonPayload, except: String? = nil) {
        for index in state.plans.indices where state.plans[index].status == .ready && state.plans[index].id != except {
            state.plans[index].status = .stale
            state.plans[index].updatedAt = Date()
            publish(.plan_stale, Schemas.PlanStaleEvent.Value2Payload.DataPayload(
                planId: state.plans[index].id, reason: reason))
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
        case .stock, .restock:
            let builds = (item?.size.workRatio ?? 0) > 0
            return [.check, .preflight, .download, .verify] + (builds ? [.build] : []) + [.activate, .health, .cleanup]
        case .verify: return [.verify]
        case .move: return [.preflight, .verify, .activate, .cleanup]
        case .remove: return [.cleanup]
        }
    }

    func makeJob(
        for entry: Schemas.StockEntry, kind: Schemas.JobKind, trigger: Schemas.JobTrigger, planId: String? = nil
    ) -> Schemas.Job {
        let item = catalog.item(entry.itemId)
        let variant = item?.variants.first { $0.id == entry.variant }
        let total: Int? = switch kind {
        case .stock, .restock: variant?.approxBytes
        case .verify, .move: entry.bytes
        case .remove: nil
        }
        return Schemas.Job(
            id: newId("job"), stockId: entry.id, itemId: entry.itemId, title: entry.title, kind: kind,
            trigger: trigger, state: .queued,
            phases: Self.phases(for: kind, item: item).map { .init(phase: $0, state: .pending) },
            progress: .init(bytesDone: 0, bytesTotal: total), fromVersion: entry.version, planId: planId,
            createdAt: Date())
    }

    func enqueue(_ job: Schemas.Job) {
        state.jobs.insert(job, at: 0)
        if let index = stockIndex(job.stockId) {
            state.stock[index].currentJobId = job.id
            state.stock[index].waitingReason = state.queuePaused ? .queuePaused : .concurrency
            publish(.stock_updated, state.stock[index])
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
            } else if !online && (job.kind == .stock || job.kind == .restock) {
                reason = .offline
            } else if isLarge(job) ? large >= 1 : small >= state.settings.downloads.maxSmallDownloads {
                reason = .concurrency
            } else {
                reason = nil
            }
            if let reason {
                if job.waitingReason != reason {
                    state.jobs[index].waitingReason = reason
                    if let stock = stockIndex(job.stockId) { state.stock[stock].waitingReason = reason }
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
            if let stock = stockIndex(job.stockId) {
                state.stock[stock].waitingReason = nil
                state.stock[stock].currentJobId = job.id
                switch job.kind {
                case .stock: state.stock[stock].state = .stocking
                case .restock, .move: state.stock[stock].state = state.stock[stock].bytes == nil ? .stocking : .updating
                case .remove: state.stock[stock].state = .removing
                case .verify: break
                }
                publish(.stock_updated, state.stock[stock])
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
                jobId: state.jobs[index].id, stockId: state.jobs[index].stockId, phase: phase, progress: progress))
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
        case .preflight: "Checking free space"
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
        if job.kind == .stock || job.kind == .restock { job.toVersion = version }
        job.resultMessage = switch job.kind {
        case .stock: "Stocked \(version)."
        case .restock: "Updated to \(version)."
        case .verify: "Every file matches its checksum."
        case .move: "Moved."
        case .remove: "Removed."
        }
        state.jobs[index] = job
        publish(.job_state, job)

        guard let stock = stockIndex(job.stockId) else { return }
        let volumeId = state.stock[stock].volumeId
        if job.kind == .remove {
            state.stock.remove(at: stock)
            publish(.stock_removed, Schemas.StockRemovedEvent.Value2Payload.DataPayload(stockId: job.stockId))
        } else {
            var entry = state.stock[stock]
            entry.state = .ready
            entry.currentJobId = nil
            entry.waitingReason = nil
            entry.lastCheckedAt = now
            entry.lastResult = .succeeded
            entry.lastError = nil
            entry.freshness = .fresh
            if job.kind == .stock || job.kind == .restock {
                entry.version = version
                entry.lastRestockedAt = now
                entry.bytes = Int(planner.stored(entry.withBytes(nil)))
                entry.served = true
                entry.portalPath = entry.portalPath ?? "/library/\(entry.itemId)"
            }
            entry.nextCheckAt = now.addingTimeInterval(7 * 86400)
            state.stock[stock] = entry
            publish(.stock_updated, entry)
        }
        refreshVolumes()
        if let volume = state.volumes.first(where: { $0.id == volumeId }) { publish(.volume_changed, volume) }
        markPlansStale(.stockChanged)
        publishQueue()
    }

    static func releaseVersion(_ date: Date) -> String {
        let components = Calendar(identifier: .gregorian).dateComponents(in: TimeZone(identifier: "UTC")!, from: date)
        return String(format: "%04d-%02d", components.year ?? 2026, components.month ?? 1)
    }
}

extension Schemas.StockEntry {
    func withBytes(_ bytes: Int?) -> Self {
        var copy = self
        copy.bytes = bytes
        copy.state = .stocking
        return copy
    }
}
