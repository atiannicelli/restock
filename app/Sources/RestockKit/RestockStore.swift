import Foundation
import Observation
import OpenAPIRuntime
import RestockAPI

/// The app's view of restockd: everything the screens show, kept current by the event stream.
@MainActor
@Observable
public final class RestockStore {
    public enum Connection: Equatable, Sendable {
        case connecting
        case connected
        case unreachable(String)
    }

    public let api: any APIProtocol
    /// Prepares volumes before they're adopted.
    public let helper: any PrivilegedHelper

    public private(set) var connection: Connection = .connecting
    public private(set) var system: Schemas.System?
    public private(set) var settings: Schemas.Settings?
    public private(set) var stock: [Schemas.StockEntry] = []
    public private(set) var queue: Schemas.Queue?
    /// Jobs that finished while the app was watching, newest first.
    public private(set) var recentJobs: [Schemas.Job] = []
    public private(set) var services: [Schemas.Service] = []
    public private(set) var lan: Schemas.LanState?
    public private(set) var lanSettings: Schemas.LanSettings?
    public private(set) var connectivity: Schemas.Connectivity?
    public private(set) var alerts: [Schemas.Alert] = []
    public private(set) var volumes: [Schemas.Volume] = []
    public private(set) var storage: Schemas.StorageOverview?
    public private(set) var readiness: Schemas.ReadinessOverview?
    public private(set) var catalogInfo: Schemas.CatalogInfo?
    /// Bumped when the catalog changes, so catalog screens reload.
    public private(set) var catalogRevision = 0

    /// The most recent failed action, shown as a banner until dismissed.
    public var lastError: String?
    /// Whether `lastError` is one the user fixes in System Settings › Privacy & Security › Full Disk Access.
    public private(set) var lastErrorNeedsFullDiskAccess = false

    /// The plan the storage plan sheet is showing; plan events are forwarded to it.
    public weak var activePlan: PlanModel?

    @ObservationIgnored private var eventTask: Task<Void, Never>?
    @ObservationIgnored private var storageRefresh: Task<Void, Never>?

    public init(api: any APIProtocol, helper: any PrivilegedHelper) {
        self.api = api
        self.helper = helper
    }

    // MARK: Lifecycle

    /// Loads everything, then follows the event stream until `stop()`.
    public func start() {
        guard eventTask == nil else { return }
        eventTask = Task { [weak self, api] in
            for await element in AdminEventStream(api: api).elements() {
                guard let self else { return }
                switch element {
                case .connected:
                    await self.refresh()
                case .event(let event):
                    self.apply(event)
                case .disconnected(let error, _):
                    self.connection = .unreachable(Self.describe(error))
                }
            }
        }
    }

    public func stop() {
        eventTask?.cancel()
        eventTask = nil
    }

    /// Reloads all state. Called on connect and on `resync`.
    public func refresh() async {
        do {
            _ = try await APIError.unwrap(api.getHealth()) { try $0.ok.body.json }
        } catch {
            connection = .unreachable(Self.describe(error))
            return
        }
        async let system = APIError.unwrap(api.getSystem()) { try $0.ok.body.json }
        async let settings = APIError.unwrap(api.getSettings()) { try $0.ok.body.json }
        async let stock = APIError.unwrap(api.listStock()) { try $0.ok.body.json.entries }
        async let queue = APIError.unwrap(api.getQueue()) { try $0.ok.body.json }
        async let services = APIError.unwrap(api.listServices()) { try $0.ok.body.json.services }
        async let lan = APIError.unwrap(api.getLan()) { try $0.ok.body.json }
        async let lanSettings = APIError.unwrap(api.getLanSettings()) { try $0.ok.body.json }
        async let connectivity = APIError.unwrap(api.getConnectivity()) { try $0.ok.body.json }
        async let alerts = APIError.unwrap(api.listAlerts(query: .init(state: .open))) { try $0.ok.body.json.alerts }
        async let volumes = APIError.unwrap(api.listVolumes()) { try $0.ok.body.json.volumes }
        async let storage = APIError.unwrap(api.getStorage()) { try $0.ok.body.json }
        async let readiness = APIError.unwrap(api.getReadiness()) { try $0.ok.body.json }
        async let catalog = APIError.unwrap(api.getCatalog()) { try $0.ok.body.json }
        do {
            self.system = try await system
            self.settings = try await settings
            self.stock = try await stock
            self.queue = try await queue
            self.services = try await services
            self.lan = try await lan
            self.lanSettings = try await lanSettings
            self.connectivity = try await connectivity
            self.alerts = try await alerts
            self.volumes = try await volumes
            self.storage = try await storage
            self.readiness = try await readiness
            self.catalogInfo = try await catalog
            catalogRevision += 1
            connection = .connected
        } catch {
            connection = .unreachable(Self.describe(error))
        }
    }

    // MARK: Events

    public func apply(_ event: Schemas.Event) {
        switch event {
        case .job_progress(let e):
            let data = e.value2.data
            updateRunningJob(data.jobId) { job in
                job.progress = data.progress
                job.phase = .init(value1: data.phase)
            }
        case .job_state(let e):
            upsertJob(e.value2.data)
        case .stock_updated(let e):
            upsert(&stock, e.value2.data)
        case .stock_removed(let e):
            stock.removeAll { $0.id == e.value2.data.stockId }
        case .plan_updated(let e):
            if activePlan?.planId == e.value2.data.id { activePlan?.receive(e.value2.data) }
        case .plan_stale(let e):
            if activePlan?.planId == e.value2.data.planId { activePlan?.markStale(Format.staleReason(e.value2.data.reason)) }
        case .queue_state(let e):
            queue = e.value2.data
        case .service_state(let e):
            upsert(&services, e.value2.data)
        case .lan_state(let e):
            lan = e.value2.data
        case .connectivity(let e):
            connectivity = e.value2.data
        case .alert(let e):
            let alert = e.value2.data
            if alert.state == .open {
                upsert(&alerts, alert, atFront: true)
            } else {
                alerts.removeAll { $0.id == alert.id }
            }
        case .catalog_updated(let e):
            catalogInfo = e.value2.data
            catalogRevision += 1
        case .volume_changed(let e):
            upsert(&volumes, e.value2.data)
            scheduleStorageRefresh()
        case .readiness_updated(let e):
            applyReadiness(e.value2.data)
        case .resync:
            Task { await refresh() }
        }
    }

    private func updateRunningJob(_ id: String, _ update: (inout Schemas.Job) -> Void) {
        guard var queue, let index = queue.running.firstIndex(where: { $0.id == id }) else { return }
        update(&queue.running[index])
        self.queue = queue
    }

    private func upsertJob(_ job: Schemas.Job) {
        var queue = self.queue ?? .init(paused: false, running: [], queued: [], limits: .init(largeDownloads: ._1, smallDownloads: 3, builds: ._1, largeThresholdBytes: 1 << 30))
        queue.running.removeAll { $0.id == job.id }
        queue.queued.removeAll { $0.id == job.id }
        switch job.state {
        case .running: queue.running.append(job)
        case .queued: queue.queued.append(job)
        case .succeeded, .failed, .cancelled, .skipped:
            recentJobs.removeAll { $0.id == job.id }
            recentJobs.insert(job, at: 0)
            if recentJobs.count > 50 { recentJobs.removeLast(recentJobs.count - 50) }
        }
        self.queue = queue
    }

    func applyReadiness(_ run: Schemas.ReadinessRun) {
        var overview = readiness ?? .init()
        let finished = [.passed, .warned, .failed, .cancelled].contains(run.state)
        if finished {
            if overview.running?.id == run.id { overview.running = nil }
            switch run.level {
            case .quick: overview.quick = run
            case .full: overview.full = run
            case .offlineDrill: overview.offlineDrill = run
            }
        } else {
            overview.running = run
        }
        readiness = overview
    }

    private func scheduleStorageRefresh() {
        storageRefresh?.cancel()
        storageRefresh = Task { [weak self, api] in
            try? await Task.sleep(for: .milliseconds(300))
            guard !Task.isCancelled else { return }
            if let storage = try? await APIError.unwrap(api.getStorage(), { try $0.ok.body.json }) {
                self?.storage = storage
            }
        }
    }

    private func upsert<T: Identifiable>(_ list: inout [T], _ value: T, atFront: Bool = false) {
        if let index = list.firstIndex(where: { $0.id == value.id }) {
            list[index] = value
        } else if atFront {
            list.insert(value, at: 0)
        } else {
            list.append(value)
        }
    }

    // MARK: Derived state

    public var needsSetup: Bool {
        connection == .connected && system != nil && system?.setupCompletedAt == nil
    }

    /// Waits until restockd answers, then reports whether setup is unfinished. restockd may still be starting when the
    /// app opens, for example just after it was installed or updated.
    public func needsSetupOnceConnected(poll: Duration = .seconds(1)) async -> Bool {
        while connection != .connected {
            do { try await Task.sleep(for: poll) } catch { return false }
        }
        return needsSetup
    }

    public var runningJobs: [Schemas.Job] { queue?.running ?? [] }
    public var queuedJobs: [Schemas.Job] { queue?.queued ?? [] }

    /// The entry's active job. Falls back to the stock id, since a job queued here may arrive before the entry update.
    public func job(for entry: Schemas.StockEntry) -> Schemas.Job? {
        let active = runningJobs + queuedJobs
        if let id = entry.currentJobId, let job = active.first(where: { $0.id == id }) { return job }
        return active.first { $0.stockId == entry.id }
    }

    public func volume(id: String?) -> Schemas.Volume? {
        volumes.first { $0.id == id }
    }

    public var isOffline: Bool {
        guard let state = connectivity?.state else { return false }
        return state == .offline || state == .noNetwork
    }

    /// The newest finished readiness run of any level.
    public var latestReadiness: Schemas.ReadinessRun? {
        [readiness?.quick, readiness?.full, readiness?.offlineDrill]
            .compactMap { $0 }
            .max { $0.startedAt < $1.startedAt }
    }

    public enum Health: Equatable, Sendable {
        case unreachable
        case ok
        case busy
        case attention
        case offlineSharing
    }

    /// The menu-bar summary: one state, one line of text.
    public var health: Health {
        switch connection {
        case .connecting, .unreachable: return .unreachable
        case .connected: break
        }
        if isOffline && lan?.sharing == true { return .offlineSharing }
        if alerts.contains(where: { $0.severity != .info }) || stock.contains(where: { $0.state == .failed }) { return .attention }
        if !runningJobs.isEmpty { return .busy }
        return .ok
    }

    public var healthSummary: String {
        switch health {
        case .unreachable: return "restockd isn't running"
        case .offlineSharing: return "Offline, sharing on \(lan?.urls.first ?? "the local network")"
        case .attention:
            let count = alerts.filter { $0.severity != .info }.count + stock.filter { $0.state == .failed }.count
            return count == 1 ? "1 item needs attention" : "\(count) items need attention"
        case .busy:
            let count = runningJobs.count
            return count == 1 ? "Stocking \(runningJobs[0].title)" : "Stocking \(count) items"
        case .ok:
            let ready = stock.filter { $0.state == .ready }.count
            return "\(ready) of \(stock.count) items ready"
        }
    }

    // MARK: Actions

    /// Runs an action, keeping its error in `lastError` for the banner. Returns whether it succeeded.
    @discardableResult
    public func perform(_ action: () async throws -> Void) async -> Bool {
        do {
            try await action()
            return true
        } catch {
            lastError = Self.describe(error)
            lastErrorNeedsFullDiskAccess = (error as? PrivilegedHelperError)?.isFullDiskAccess ?? false
            return false
        }
    }

    /// Clears the error banner, and the setting it points at.
    public func dismissError() {
        lastError = nil
        lastErrorNeedsFullDiskAccess = false
    }

    public func restockNow(_ entry: Schemas.StockEntry, force: Bool = false) async {
        await perform {
            let job = try await APIError.unwrap(
                api.restockNow(path: .init(stockId: entry.id), body: .json(.init(force: force)))
            ) { try $0.accepted.body.json }
            upsertJob(job)
        }
    }

    public func setPaused(_ entry: Schemas.StockEntry, _ paused: Bool) async {
        await updateEntry(entry, .init(paused: paused))
    }

    /// Sets a schedule override, or returns to the catalog default with `nil`.
    public func setSchedule(_ entry: Schemas.StockEntry, _ schedule: Schemas.CatalogSchedule?) async {
        let value: Schemas.StockEntryPatch.SchedulePayload =
            schedule.map { .CatalogSchedule($0) } ?? .ExplicitNull(.null)
        await updateEntry(entry, .init(schedule: value))
    }

    private func updateEntry(_ entry: Schemas.StockEntry, _ patch: Schemas.StockEntryPatch) async {
        await perform {
            let updated = try await APIError.unwrap(
                api.updateStockEntry(path: .init(stockId: entry.id), body: .json(patch))
            ) { try $0.ok.body.json }
            upsert(&stock, updated)
        }
    }

    public func pauseQueue(_ paused: Bool) async {
        await perform {
            queue = paused
                ? try await APIError.unwrap(api.pauseQueue()) { try $0.ok.body.json }
                : try await APIError.unwrap(api.resumeQueue()) { try $0.ok.body.json }
        }
    }

    public func cancelJob(_ job: Schemas.Job) async {
        await perform {
            upsertJob(try await APIError.unwrap(api.cancelJob(path: .init(jobId: job.id))) { try $0.accepted.body.json })
        }
    }

    public enum ServiceAction: Sendable { case start, stop, restart }

    public func service(_ service: Schemas.Service, _ action: ServiceAction) async {
        await perform {
            let path = Operations.StartService.Input.Path(serviceId: service.id)
            let updated: Schemas.Service
            switch action {
            case .start:
                updated = try await APIError.unwrap(api.startService(path: path)) { try $0.accepted.body.json }
            case .stop:
                updated = try await APIError.unwrap(api.stopService(path: .init(serviceId: service.id))) { try $0.accepted.body.json }
            case .restart:
                updated = try await APIError.unwrap(api.restartService(path: .init(serviceId: service.id))) { try $0.accepted.body.json }
            }
            upsert(&services, updated)
        }
    }

    public func setSharing(_ enabled: Bool) async {
        await perform {
            lan = try await APIError.unwrap(api.setSharing(body: .json(.init(enabled: enabled)))) { try $0.ok.body.json }
        }
    }

    public func setHomeNetwork(_ home: Bool) async {
        await perform {
            lan = try await APIError.unwrap(api.setHomeNetwork(body: .json(.init(home: home)))) { try $0.ok.body.json }
        }
    }

    @discardableResult
    public func updateLanSettings(_ patch: Schemas.LanSettingsPatch) async -> Bool {
        await perform {
            lanSettings = try await APIError.unwrap(api.updateLanSettings(body: .json(patch))) { try $0.ok.body.json }
        }
    }

    public func acknowledge(_ alert: Schemas.Alert) async {
        await perform {
            _ = try await APIError.unwrap(api.acknowledgeAlert(path: .init(alertId: alert.id))) { try $0.ok.body.json }
            alerts.removeAll { $0.id == alert.id }
        }
    }

    public func runReadiness(_ level: Schemas.ReadinessLevel) async {
        await perform {
            applyReadiness(try await APIError.unwrap(api.runReadiness(body: .json(.init(level: level)))) { try $0.accepted.body.json })
        }
    }

    public func continueReadiness(_ run: Schemas.ReadinessRun) async {
        await perform {
            applyReadiness(try await APIError.unwrap(api.continueReadinessRun(path: .init(runId: run.id))) { try $0.accepted.body.json })
        }
    }

    public func cancelReadiness(_ run: Schemas.ReadinessRun) async {
        await perform {
            applyReadiness(try await APIError.unwrap(api.cancelReadinessRun(path: .init(runId: run.id))) { try $0.accepted.body.json })
        }
    }

    /// Has restock-helper prepare the volume's `Restock/` folder if restockd says it needs it, then adopts the volume.
    public func adoptVolume(_ volume: Schemas.Volume, primary: Bool) async {
        await perform {
            if Self.needsPreparing(volume) {
                guard let mountPoint = volume.mountPoint else {
                    throw PrivilegedHelperError.failed("Connect \(volume.name) and try again.")
                }
                try await helper.prepareVolume(mountPoint: mountPoint)
            }
            let result = try await APIError.unwrap(
                api.adoptVolume(path: .init(volumeId: volume.id), body: .json(.init(primary: primary)))
            ) { try $0.ok.body.json }
            upsert(&volumes, result.volume)
            for entry in result.imported { upsert(&stock, entry) }
        }
    }

    static func needsPreparing(_ volume: Schemas.Volume) -> Bool {
        volume.prepared != true || volume.issues.contains(.notPrepared) || volume.issues.contains(.ownershipDisabled)
    }

    public func setPrimaryVolume(_ volume: Schemas.Volume) async {
        await perform {
            let updated = try await APIError.unwrap(
                api.updateVolume(path: .init(volumeId: volume.id), body: .json(.init(primary: true)))
            ) { try $0.ok.body.json }
            for index in volumes.indices { volumes[index].primary = volumes[index].id == updated.id }
            upsert(&volumes, updated)
        }
    }

    public func syncCatalog() async {
        await perform {
            let result = try await APIError.unwrap(api.syncCatalog()) { try $0.ok.body.json }
            catalogInfo = result.catalog
            catalogRevision += 1
        }
    }

    public func completeSetup(at date: Date = Date()) async {
        await perform {
            settings = try await APIError.unwrap(
                api.updateSettings(body: .json(.init(setupCompletedAt: .NullableTimestamp(date))))
            ) { try $0.ok.body.json }
            system?.setupCompletedAt = date
        }
    }

    public func restartDaemon() async {
        await perform {
            let output = try await api.restartDaemon()
            guard case .accepted = output else { throw await APIError(output) }
        }
    }

    static func describe(_ error: any Error) -> String {
        if let error = error as? APIError { return error.errorDescription ?? "restockd returned \(error.status)" }
        if let error = error as? ClientError { return describe(error.underlyingError) }
        if let error = error as? LocalizedError, let text = error.errorDescription { return text }
        return String(describing: error)
    }
}
