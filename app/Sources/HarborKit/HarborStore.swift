import Foundation
import Observation
import OpenAPIRuntime
import HarborAPI

/// The app's view of harbord: everything the screens show, kept current by the event stream.
@MainActor
@Observable
public final class HarborStore {
    public enum Connection: Equatable, Sendable {
        case connecting
        case connected
        case unreachable(String)
    }

    public let api: any APIProtocol
    /// Prepares docks before they're adopted.
    public let helper: any PrivilegedHelper

    public private(set) var connection: Connection = .connecting
    public private(set) var system: Schemas.System?
    public private(set) var settings: Schemas.Settings?
    public private(set) var stores: [Schemas.StoreEntry] = []
    public private(set) var queue: Schemas.Queue?
    /// Jobs that finished while the app was watching, newest first.
    public private(set) var recentJobs: [Schemas.Job] = []
    public private(set) var services: [Schemas.Service] = []
    public private(set) var lan: Schemas.LanState?
    public private(set) var lanSettings: Schemas.LanSettings?
    public private(set) var connectivity: Schemas.Connectivity?
    public private(set) var alerts: [Schemas.Alert] = []
    public private(set) var docks: [Schemas.Dock] = []
    public private(set) var storage: Schemas.StorageOverview?
    public private(set) var seaworthy: Schemas.SeaworthyOverview?
    public private(set) var manifestInfo: Schemas.ManifestInfo?
    /// Bumped when the manifest changes, so manifest screens reload.
    public private(set) var manifestRevision = 0

    /// The most recent failed action, shown as a banner until dismissed.
    public var lastError: String?
    /// Whether `lastError` is one the user fixes in System Settings › Privacy & Security › Full Disk Access.
    public private(set) var lastErrorNeedsFullDiskAccess = false

    /// The stow plan the stow plan sheet is showing; stow plan events are forwarded to it.
    public weak var activeStowPlan: StowPlanModel?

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
        async let stores = APIError.unwrap(api.listStores()) { try $0.ok.body.json.entries }
        async let queue = APIError.unwrap(api.getQueue()) { try $0.ok.body.json }
        async let services = APIError.unwrap(api.listServices()) { try $0.ok.body.json.services }
        async let lan = APIError.unwrap(api.getLan()) { try $0.ok.body.json }
        async let lanSettings = APIError.unwrap(api.getLanSettings()) { try $0.ok.body.json }
        async let connectivity = APIError.unwrap(api.getConnectivity()) { try $0.ok.body.json }
        async let alerts = APIError.unwrap(api.listAlerts(query: .init(state: .open))) { try $0.ok.body.json.alerts }
        async let docks = APIError.unwrap(api.listDocks()) { try $0.ok.body.json.docks }
        async let storage = APIError.unwrap(api.getStorage()) { try $0.ok.body.json }
        async let seaworthy = APIError.unwrap(api.getSeaworthy()) { try $0.ok.body.json }
        async let manifest = APIError.unwrap(api.getManifest()) { try $0.ok.body.json }
        do {
            self.system = try await system
            self.settings = try await settings
            self.stores = try await stores
            self.queue = try await queue
            self.services = try await services
            self.lan = try await lan
            self.lanSettings = try await lanSettings
            self.connectivity = try await connectivity
            self.alerts = try await alerts
            self.docks = try await docks
            self.storage = try await storage
            self.seaworthy = try await seaworthy
            self.manifestInfo = try await manifest
            manifestRevision += 1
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
        case .stores_updated(let e):
            upsert(&stores, e.value2.data)
        case .stores_removed(let e):
            stores.removeAll { $0.id == e.value2.data.storeId }
        case .stowPlan_updated(let e):
            if activeStowPlan?.stowPlanId == e.value2.data.id { activeStowPlan?.receive(e.value2.data) }
        case .stowPlan_stale(let e):
            if activeStowPlan?.stowPlanId == e.value2.data.stowPlanId { activeStowPlan?.markStale(Format.staleReason(e.value2.data.reason)) }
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
        case .manifest_updated(let e):
            manifestInfo = e.value2.data
            manifestRevision += 1
        case .dock_changed(let e):
            upsert(&docks, e.value2.data)
            scheduleStorageRefresh()
        case .seaworthy_updated(let e):
            applySeaworthy(e.value2.data)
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

    func applySeaworthy(_ run: Schemas.SeaworthyRun) {
        var overview = seaworthy ?? .init()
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
        seaworthy = overview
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

    /// Waits until harbord answers, then reports whether setup is unfinished. harbord may still be starting when the
    /// app opens, for example just after it was installed or updated.
    public func needsSetupOnceConnected(poll: Duration = .seconds(1)) async -> Bool {
        while connection != .connected {
            do { try await Task.sleep(for: poll) } catch { return false }
        }
        return needsSetup
    }

    public var runningJobs: [Schemas.Job] { queue?.running ?? [] }
    public var queuedJobs: [Schemas.Job] { queue?.queued ?? [] }

    /// The entry's active job. Falls back to the store id, since a job queued here may arrive before the entry update.
    public func job(for entry: Schemas.StoreEntry) -> Schemas.Job? {
        let active = runningJobs + queuedJobs
        if let id = entry.currentJobId, let job = active.first(where: { $0.id == id }) { return job }
        return active.first { $0.storeId == entry.id }
    }

    public func dock(id: String?) -> Schemas.Dock? {
        docks.first { $0.id == id }
    }

    public var isOffline: Bool {
        guard let state = connectivity?.state else { return false }
        return state == .offline || state == .noNetwork
    }

    /// The newest finished seaworthiness run of any level.
    public var latestSeaworthy: Schemas.SeaworthyRun? {
        [seaworthy?.quick, seaworthy?.full, seaworthy?.offlineDrill]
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
        if alerts.contains(where: { $0.severity != .info }) || stores.contains(where: { $0.state == .failed }) { return .attention }
        if !runningJobs.isEmpty { return .busy }
        return .ok
    }

    public var healthSummary: String {
        switch health {
        case .unreachable: return "harbord isn't running"
        case .offlineSharing: return "Offline, sharing on \(lan?.urls.first ?? "the local network")"
        case .attention:
            let count = alerts.filter { $0.severity != .info }.count + stores.filter { $0.state == .failed }.count
            return count == 1 ? "1 item needs attention" : "\(count) items need attention"
        case .busy:
            let count = runningJobs.count
            return count == 1 ? "Stowing \(runningJobs[0].title)" : "Stowing \(count) items"
        case .ok:
            let ready = stores.filter { $0.state == .ready }.count
            return "\(ready) of \(stores.count) items ready"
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

    public func resupplyNow(_ entry: Schemas.StoreEntry, force: Bool = false) async {
        await perform {
            let job = try await APIError.unwrap(
                api.resupplyNow(path: .init(storeId: entry.id), body: .json(.init(force: force)))
            ) { try $0.accepted.body.json }
            upsertJob(job)
        }
    }

    public func setPaused(_ entry: Schemas.StoreEntry, _ paused: Bool) async {
        await updateEntry(entry, .init(paused: paused))
    }

    /// Sets a schedule override, or returns to the manifest default with `nil`.
    public func setSchedule(_ entry: Schemas.StoreEntry, _ schedule: Schemas.CatalogSchedule?) async {
        let value: Schemas.StoreEntryPatch.SchedulePayload =
            schedule.map { .CatalogSchedule($0) } ?? .ExplicitNull(.null)
        await updateEntry(entry, .init(schedule: value))
    }

    private func updateEntry(_ entry: Schemas.StoreEntry, _ patch: Schemas.StoreEntryPatch) async {
        await perform {
            let updated = try await APIError.unwrap(
                api.updateStoreEntry(path: .init(storeId: entry.id), body: .json(patch))
            ) { try $0.ok.body.json }
            upsert(&stores, updated)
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

    public func runSeaworthy(_ level: Schemas.SeaworthyLevel) async {
        await perform {
            applySeaworthy(try await APIError.unwrap(api.runSeaworthy(body: .json(.init(level: level)))) { try $0.accepted.body.json })
        }
    }

    public func continueSeaworthy(_ run: Schemas.SeaworthyRun) async {
        await perform {
            applySeaworthy(try await APIError.unwrap(api.continueSeaworthyRun(path: .init(runId: run.id))) { try $0.accepted.body.json })
        }
    }

    public func cancelSeaworthy(_ run: Schemas.SeaworthyRun) async {
        await perform {
            applySeaworthy(try await APIError.unwrap(api.cancelSeaworthyRun(path: .init(runId: run.id))) { try $0.accepted.body.json })
        }
    }

    /// Has harbor-helper prepare the dock's `SnugHarbor/` folder if harbord says it needs it, then adopts the dock.
    public func adoptDock(_ dock: Schemas.Dock, primary: Bool) async {
        await perform {
            if Self.needsPreparing(dock) {
                guard let mountPoint = dock.mountPoint else {
                    throw PrivilegedHelperError.failed("Connect \(dock.name) and try again.")
                }
                try await helper.prepareDock(mountPoint: mountPoint)
            }
            let result = try await APIError.unwrap(
                api.adoptDock(path: .init(dockId: dock.id), body: .json(.init(primary: primary)))
            ) { try $0.ok.body.json }
            upsert(&docks, result.dock)
            for entry in result.imported { upsert(&stores, entry) }
        }
    }

    static func needsPreparing(_ dock: Schemas.Dock) -> Bool {
        dock.prepared != true || dock.issues.contains(.notPrepared) || dock.issues.contains(.ownershipDisabled)
    }

    public func setPrimaryDock(_ dock: Schemas.Dock) async {
        await perform {
            let updated = try await APIError.unwrap(
                api.updateDock(path: .init(dockId: dock.id), body: .json(.init(primary: true)))
            ) { try $0.ok.body.json }
            for index in docks.indices { docks[index].primary = docks[index].id == updated.id }
            upsert(&docks, updated)
        }
    }

    public func syncManifest() async {
        await perform {
            let result = try await APIError.unwrap(api.syncManifest()) { try $0.ok.body.json }
            manifestInfo = result.manifest
            manifestRevision += 1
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
        if let error = error as? APIError { return error.errorDescription ?? "harbord returned \(error.status)" }
        if let error = error as? ClientError { return describe(error.underlyingError) }
        if let error = error as? LocalizedError, let text = error.errorDescription { return text }
        return String(describing: error)
    }
}
