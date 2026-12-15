import Foundation
import HTTPTypes
import OpenAPIRuntime
import HarborAPI

// MARK: System, settings and volumes

extension MockAdminAPI {
    public func getHealth(_ input: Operations.GetHealth.Input) async throws -> Operations.GetHealth.Output {
        .ok(.init(body: .json(.init(status: .ok, version: state.system.version))))
    }

    public func getSystem(_ input: Operations.GetSystem.Input) async throws -> Operations.GetSystem.Output {
        .ok(.init(body: .json(state.system)))
    }

    public func restartDaemon(_ input: Operations.RestartDaemon.Input) async throws -> Operations.RestartDaemon.Output {
        state.system.startedAt = Date()
        return .accepted(.init())
    }

    public func getSettings(_ input: Operations.GetSettings.Input) async throws -> Operations.GetSettings.Output {
        .ok(.init(body: .json(state.settings)))
    }

    static func validWindow(_ window: Schemas.TimeWindow) -> Bool {
        let pattern = /^([01][0-9]|2[0-3]):[0-5][0-9]$/
        return window.start.wholeMatch(of: pattern) != nil && window.end.wholeMatch(of: pattern) != nil
    }

    public func updateSettings(_ input: Operations.UpdateSettings.Input) async throws -> Operations.UpdateSettings.Output {
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        var settings = state.settings
        if let downloads = patch.downloads {
            switch downloads.bandwidthLimitBps {
            case .case1(let limit):
                guard limit >= 100_000 else {
                    return .unprocessableContent(Self.invalid("/downloads/bandwidth_limit_bps", "Use at least 100 kB/s."))
                }
                settings.downloads.bandwidthLimitBps = limit
            case .ExplicitNull: settings.downloads.bandwidthLimitBps = nil
            case nil: break
            }
            switch downloads.defaultWindow {
            case .TimeWindow(let window):
                guard Self.validWindow(window) else {
                    return .unprocessableContent(Self.invalid("/downloads/default_window", "Use 24-hour HH:MM times."))
                }
                settings.downloads.defaultWindow = .init(value1: window)
            case .ExplicitNull: settings.downloads.defaultWindow = nil
            case nil: break
            }
            if let small = downloads.maxSmallDownloads {
                guard (1...8).contains(small) else {
                    return .unprocessableContent(Self.invalid("/downloads/max_small_downloads", "Choose 1 to 8."))
                }
                settings.downloads.maxSmallDownloads = small
            }
        }
        if let storage = patch.storage {
            if let percent = storage.reservePercent {
                guard (0...50).contains(percent) else {
                    return .unprocessableContent(Self.invalid("/storage/reserve_percent", "Choose 0 to 50 percent."))
                }
                settings.storage.reservePercent = percent
            }
            if let minimum = storage.reserveMinBytes {
                guard minimum >= 0 else {
                    return .unprocessableContent(Self.invalid("/storage/reserve_min_bytes", "Can't be negative."))
                }
                settings.storage.reserveMinBytes = minimum
            }
        }
        if let catalogPatch = patch.catalog {
            if let url = catalogPatch.url {
                guard let parsed = URL(string: url), parsed.scheme == "https" else {
                    return .unprocessableContent(Self.invalid("/catalog/url", "Use an https URL."))
                }
                settings.catalog.url = url
            }
            if let autoSync = catalogPatch.autoSync { settings.catalog.autoSync = autoSync }
        }
        switch patch.setupCompletedAt {
        case .NullableTimestamp(let date): settings.setupCompletedAt = date
        case .ExplicitNull: settings.setupCompletedAt = nil
        case nil: break
        }
        let reserveChanged = settings.storage.reservePercent != state.settings.storage.reservePercent
            || settings.storage.reserveMinBytes != state.settings.storage.reserveMinBytes
        state.settings = settings
        state.system.setupCompletedAt = settings.setupCompletedAt
        if reserveChanged {
            refreshVolumes()
            markPlansStale(.freeSpaceChanged)
        }
        startQueuedJobs()
        return .ok(.init(body: .json(settings)))
    }

    func volumeIndex(_ id: String) -> Int? { state.volumes.firstIndex { $0.id == id } }

    public func listVolumes(_ input: Operations.ListVolumes.Input) async throws -> Operations.ListVolumes.Output {
        .ok(.init(body: .json(.init(volumes: state.volumes))))
    }

    public func getVolume(_ input: Operations.GetVolume.Input) async throws -> Operations.GetVolume.Output {
        guard let index = volumeIndex(input.path.volumeId) else { return .notFound(Self.notFound("volume")) }
        return .ok(.init(body: .json(state.volumes[index])))
    }

    func makePrimary(_ index: Int) {
        for other in state.volumes.indices where state.volumes[other].primary && other != index {
            state.volumes[other].primary = false
            publish(.volume_changed, state.volumes[other])
        }
        state.volumes[index].primary = true
    }

    public func updateVolume(_ input: Operations.UpdateVolume.Input) async throws -> Operations.UpdateVolume.Output {
        guard let index = volumeIndex(input.path.volumeId) else { return .notFound(Self.notFound("volume")) }
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        if patch.primary == true {
            guard state.volumes[index].adopted else {
                return .conflict(Self.conflict(Self.problem(
                    "volume_not_prepared", 409, "Drive not in use",
                    detail: "Use \(state.volumes[index].name) for Snug Harbor before making it the primary drive.")))
            }
            makePrimary(index)
        }
        switch patch.reserveOverrideBytes {
        case .case1(let bytes):
            guard bytes >= 0 else {
                return .unprocessableContent(Self.invalid("/reserve_override_bytes", "Can't be negative."))
            }
            state.volumes[index].reserveOverrideBytes = bytes
        case .ExplicitNull: state.volumes[index].reserveOverrideBytes = nil
        case nil: break
        }
        refreshVolumes()
        markPlansStale(.volumeChanged)
        publish(.volume_changed, state.volumes[index])
        return .ok(.init(body: .json(state.volumes[index])))
    }

    public func adoptVolume(_ input: Operations.AdoptVolume.Input) async throws -> Operations.AdoptVolume.Output {
        guard let index = volumeIndex(input.path.volumeId) else { return .notFound(Self.notFound("volume")) }
        let volume = state.volumes[index]
        if volume.state == .offline {
            return .conflict(Self.conflict(Self.problem(
                "volume_offline", 409, "Drive not connected", detail: "Connect \(volume.name) and try again.")))
        }
        if volume.issues.contains(.unsupportedFilesystem) || volume.issues.contains(.notPrepared) || volume.prepared == false {
            return .conflict(Self.conflict(Self.problem(
                "volume_not_prepared", 409, "Drive needs preparing",
                detail: "Erase \(volume.name) as APFS and turn on ownership before using it for Snug Harbor.")))
        }
        var primary = false
        if case .json(let body)? = input.body { primary = body.primary ?? false }
        state.volumes[index].adopted = true
        if primary || !state.volumes.contains(where: { $0.primary && $0.adopted && $0.id != volume.id }) {
            makePrimary(index)
        }
        refreshVolumes()
        markPlansStale(.volumeChanged)
        publish(.volume_changed, state.volumes[index])
        return .ok(.init(body: .json(.init(volume: state.volumes[index], imported: [], verifyJobs: []))))
    }

    public func releaseVolume(_ input: Operations.ReleaseVolume.Input) async throws -> Operations.ReleaseVolume.Output {
        guard let index = volumeIndex(input.path.volumeId) else { return .notFound(Self.notFound("volume")) }
        let entries = state.stock.filter { $0.volumeId == input.path.volumeId }
        guard entries.isEmpty else {
            return .conflict(Self.conflict(Self.problem(
                "volume_in_use", 409, "Drive still holds stock",
                detail: "Move or remove the \(entries.count) items on \(state.volumes[index].name) first.")))
        }
        state.volumes[index].adopted = false
        state.volumes[index].primary = false
        if let next = state.volumes.indices.first(where: { state.volumes[$0].adopted }),
           !state.volumes.contains(where: { $0.primary }) {
            makePrimary(next)
        }
        refreshVolumes()
        markPlansStale(.volumeChanged)
        publish(.volume_changed, state.volumes[index])
        return .ok(.init(body: .json(state.volumes[index])))
    }

    public func getLogs(_ input: Operations.GetLogs.Input) async throws -> Operations.GetLogs.Output {
        let stamp = ISO8601DateFormatter()
        var lines = ["\(stamp.string(from: state.system.startedAt)) info harbord \(state.system.version) started"]
        for job in state.jobs.reversed() {
            lines.append("\(stamp.string(from: job.createdAt)) info job \(job.id) \(job.kind.rawValue) \(job.itemId) \(job.state.rawValue)")
        }
        for alert in state.alerts.reversed() {
            lines.append("\(stamp.string(from: alert.createdAt)) \(alert.severity == .info ? "info" : "warn") alert \(alert.code.rawValue): \(alert.title)")
        }
        return .ok(.init(body: .plainText(Self.text(lines.suffix(input.query.tail ?? 500)))))
    }

    public func getDiagnosticsBundle(_ input: Operations.GetDiagnosticsBundle.Input) async throws -> Operations.GetDiagnosticsBundle.Output {
        let emptyZip: [UInt8] = [0x50, 0x4B, 0x05, 0x06] + Array(repeating: 0, count: 18)
        return .ok(.init(body: .applicationZip(HTTPBody(emptyZip))))
    }
}

// MARK: Services, sharing and connectivity

extension MockAdminAPI {
    func serviceIndex(_ id: Schemas.ServiceId) -> Int? { state.services.firstIndex { $0.id == id } }

    public func listServices(_ input: Operations.ListServices.Input) async throws -> Operations.ListServices.Output {
        .ok(.init(body: .json(.init(services: state.services))))
    }

    public func getService(_ input: Operations.GetService.Input) async throws -> Operations.GetService.Output {
        guard let index = serviceIndex(input.path.serviceId) else { return .notFound(Self.notFound("service")) }
        return .ok(.init(body: .json(state.services[index])))
    }

    func controllable(_ index: Int) -> Schemas.Problem? {
        let service = state.services[index]
        if service.kind == .builtin {
            return Self.problem(
                "service_not_controllable", 409, "Built in", detail: "\(service.title) runs inside harbord.")
        }
        if service.state == .unavailable {
            return Self.problem(
                "service_not_controllable", 409, "Not available",
                detail: service.stateReason ?? "\(service.title) isn't stocked.")
        }
        return nil
    }

    func setService(_ index: Int, running: Bool) {
        let now = Date()
        state.services[index].state = running ? .running : .stopped
        state.services[index].stateReason = running ? nil : "Stopped from the menu bar app."
        state.services[index].startedAt = running ? now : nil
        state.services[index].pid = running ? Int.random(in: 400...9000) : nil
        state.services[index].lastProbeAt = now
        state.services[index].lastProbeOk = running
        publish(.service_state, state.services[index])
    }

    public func startService(_ input: Operations.StartService.Input) async throws -> Operations.StartService.Output {
        guard let index = serviceIndex(input.path.serviceId) else { return .notFound(Self.notFound("service")) }
        if let problem = controllable(index) { return .conflict(Self.conflict(problem)) }
        setService(index, running: true)
        return .accepted(.init(body: .json(state.services[index])))
    }

    public func stopService(_ input: Operations.StopService.Input) async throws -> Operations.StopService.Output {
        guard let index = serviceIndex(input.path.serviceId) else { return .notFound(Self.notFound("service")) }
        if let problem = controllable(index) { return .conflict(Self.conflict(problem)) }
        setService(index, running: false)
        return .accepted(.init(body: .json(state.services[index])))
    }

    public func restartService(_ input: Operations.RestartService.Input) async throws -> Operations.RestartService.Output {
        guard let index = serviceIndex(input.path.serviceId) else { return .notFound(Self.notFound("service")) }
        if let problem = controllable(index) { return .conflict(Self.conflict(problem)) }
        state.services[index].restarts += 1
        setService(index, running: true)
        return .accepted(.init(body: .json(state.services[index])))
    }

    public func getServiceLog(_ input: Operations.GetServiceLog.Input) async throws -> Operations.GetServiceLog.Output {
        guard let index = serviceIndex(input.path.serviceId) else { return .notFound(Self.notFound("service")) }
        let service = state.services[index]
        let stamp = ISO8601DateFormatter()
        var lines: [String] = []
        if let started = service.startedAt {
            lines.append("\(stamp.string(from: started)) \(service.id.rawValue) listening on 127.0.0.1:\(service.port ?? 0)")
        }
        if let probe = service.lastProbeAt {
            lines.append("\(stamp.string(from: probe)) health probe \(service.lastProbeOk == true ? "ok" : "failed")")
        }
        if let error = service.lastError { lines.append(error) }
        if lines.isEmpty { lines.append("\(service.title) hasn't run yet.") }
        return .ok(.init(body: .plainText(Self.text(lines.suffix(input.query.tail ?? 500)))))
    }

    /// The Mac's address on the LAN, which a fixed-address confirmation records.
    var currentIPv4: String? { state.lan.interfaces.compactMap(\.ipv4).first }

    /// The port the gateway ends up on: the preferred one, or 8080 if another service holds it. `nil` if both are taken.
    func boundPort(_ preferred: Int) -> Int? {
        let taken = Set(state.services.filter { $0.id != .gateway }.compactMap(\.port))
        return [preferred, 8080].first { !taken.contains($0) }
    }

    func share(_ enabled: Bool, by: Schemas.LanState.EnabledByPayload) {
        state.lan.sharing = enabled
        state.lan.enabledBy = enabled ? by : nil
        state.lan.enabledAt = enabled ? Date() : nil
        state.lan.bonjour.registered = enabled
        state.lan.activeClients = enabled ? state.lan.activeClients : 0
        publish(.lan_state, state.lan)
    }

    public func getLan(_ input: Operations.GetLan.Input) async throws -> Operations.GetLan.Output {
        .ok(.init(body: .json(state.lan)))
    }

    public func setSharing(_ input: Operations.SetSharing.Input) async throws -> Operations.SetSharing.Output {
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        if body.enabled && boundPort(state.lanSettings.port) == nil {
            return .internalServerError(.init(body: .applicationProblemJson(Self.problem(
                "internal", 500, "Sharing couldn't start",
                detail: "The gateway can't listen on port \(state.lanSettings.port) or 8080."))))
        }
        share(body.enabled, by: .user)
        return .ok(.init(body: .json(state.lan)))
    }

    public func setHomeNetwork(_ input: Operations.SetHomeNetwork.Input) async throws -> Operations.SetHomeNetwork.Output {
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        guard state.lan.network != nil else {
            return .conflict(.init(body: .applicationProblemJson(Self.problem(
                "network_unknown", 409, "Network unknown",
                detail: "This network can't be identified: the Mac has no default router."))))
        }
        state.lan.network?.value1.home = body.home
        if !body.home && state.lan.enabledBy == .auto { share(false, by: .auto) }
        updateAutoShareAt()
        publish(.lan_state, state.lan)
        return .ok(.init(body: .json(state.lan)))
    }

    /// Automatic sharing only happens on a network marked as home.
    var autoShares: Bool { state.lanSettings.shareMode != .off && state.lan.network?.value1.home == true }

    func updateAutoShareAt() {
        let offline = state.connectivity.state == .offline
        switch state.lanSettings.shareMode {
        case .home:
            state.connectivity.autoShareAt = nil
            if autoShares && !state.lan.sharing { share(true, by: .auto) }
        case .outage:
            state.connectivity.autoShareAt = !offline || !autoShares || state.lan.sharing
                ? nil : state.connectivity.since.addingTimeInterval(Double(state.lanSettings.offlineMinutes) * 60)
        case .off:
            state.connectivity.autoShareAt = nil
            if state.lan.enabledBy == .auto { share(false, by: .auto) }
        }
    }

    public func getLanSettings(_ input: Operations.GetLanSettings.Input) async throws -> Operations.GetLanSettings.Output {
        .ok(.init(body: .json(state.lanSettings)))
    }

    public func updateLanSettings(_ input: Operations.UpdateLanSettings.Input) async throws -> Operations.UpdateLanSettings.Output {
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        var settings = state.lanSettings
        if let minutes = patch.offlineMinutes {
            guard (1...120).contains(minutes) else {
                return .unprocessableContent(Self.invalid("/offline_minutes", "Choose 1 to 120 minutes."))
            }
            settings.offlineMinutes = minutes
        }
        if let port = patch.port {
            guard (1...65535).contains(port) else {
                return .unprocessableContent(Self.invalid("/port", "Choose a port from 1 to 65535."))
            }
            guard boundPort(port) != nil else {
                return .unprocessableContent(Self.invalid(
                    "/port", "Port \(port) can't be used, and neither can the fallback port 8080."))
            }
            settings.port = port
        }
        if let name = patch.bonjourName {
            guard name.wholeMatch(of: /[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?/) != nil else {
                return .unprocessableContent(Self.invalid(
                    "/bonjour_name", "Use lowercase letters, digits and hyphens, like \"restock\"."))
            }
            settings.bonjourName = name
        }
        if let shareMode = patch.shareMode { settings.shareMode = shareMode }
        if let autoDisable = patch.autoDisable { settings.autoDisable = autoDisable }
        switch patch.fixedAddressConfirmed {
        case true?:
            guard let address = currentIPv4 else {
                return .unprocessableContent(Self.invalid(
                    "/fixed_address_confirmed", "Can't read this Mac's IPv4 address."))
            }
            settings.fixedAddressConfirmed = true
            settings.fixedAddressIpv4 = address
        case false?:
            settings.fixedAddressConfirmed = false
            settings.fixedAddressIpv4 = nil
        case nil: break
        }
        state.lanSettings = settings
        updateAutoShareAt()
        let port = boundPort(settings.port) ?? settings.port
        state.lan.port = port
        state.lan.bonjour.name = settings.bonjourName
        let suffix = port == 80 ? "/" : ":\(port)/"
        state.lan.urls = ["http://\(settings.bonjourName).local\(suffix)"]
            + state.lan.interfaces.compactMap { $0.ipv4.map { "http://\($0)\(suffix)" } }
        publish(.lan_state, state.lan)
        return .ok(.init(body: .json(settings)))
    }

    func setConnectivity(_ online: Bool) {
        let now = Date()
        state.connectivity.state = online ? .online : .offline
        state.connectivity.since = now
        state.connectivity.checkedAt = now
        state.connectivity.dnsOk = online
        for index in state.connectivity.probes.indices {
            state.connectivity.probes[index].ok = online
            state.connectivity.probes[index].statusCode = online ? 204 : nil
            state.connectivity.probes[index].latencyMs = online ? 38 : nil
            state.connectivity.probes[index].error = online ? nil : "The network connection was lost."
        }
        updateAutoShareAt()
        publish(.connectivity, state.connectivity)
        if online {
            raise(.internetRestored, .info, "Internet is back", "Restocking resumes on schedule.")
            startQueuedJobs()
        } else {
            raise(.internetLost, .warning, "Internet connection lost", "Snug Harbor keeps serving what's stocked.")
        }
    }

    public func getConnectivity(_ input: Operations.GetConnectivity.Input) async throws -> Operations.GetConnectivity.Output {
        .ok(.init(body: .json(state.connectivity)))
    }

    public func checkConnectivity(_ input: Operations.CheckConnectivity.Input) async throws -> Operations.CheckConnectivity.Output {
        state.connectivity.checkedAt = Date()
        publish(.connectivity, state.connectivity)
        return .ok(.init(body: .json(state.connectivity)))
    }
}

// MARK: Alerts

extension MockAdminAPI {
    public func listAlerts(_ input: Operations.ListAlerts.Input) async throws -> Operations.ListAlerts.Output {
        let wanted = input.query.state ?? .open
        let alerts = state.alerts.filter { alert in
            switch wanted {
            case .all: true
            case .open: alert.state == .open
            case .acknowledged: alert.state == .acknowledged
            case .resolved: alert.state == .resolved
            }
        }
        return .ok(.init(body: .json(.init(alerts: Array(alerts.prefix(input.query.limit ?? 50))))))
    }

    public func acknowledgeAlert(_ input: Operations.AcknowledgeAlert.Input) async throws -> Operations.AcknowledgeAlert.Output {
        guard let index = state.alerts.firstIndex(where: { $0.id == input.path.alertId }) else {
            return .notFound(Self.notFound("alert"))
        }
        if state.alerts[index].state == .open {
            state.alerts[index].state = .acknowledged
            state.alerts[index].acknowledgedAt = Date()
            publish(.alert, state.alerts[index])
        }
        return .ok(.init(body: .json(state.alerts[index])))
    }
}
