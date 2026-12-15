import Foundation
import OpenAPIRuntime
import HarborAPI

/// The mock's Immich: running once stocked, with the runtime installed and no backup yet.
struct MockPhotos: Sendable {
    var pending: Schemas.MediaUpgrade.PendingPayload?
    var rolledBack: Schemas.MediaUpgrade.RolledBackPayload?
    var runtimeInstalled: String? = "1.7.1"
}

extension MockAdminAPI {
    var photosEntry: Schemas.StockEntry? { state.stock.first { $0.itemId == "immich" } }

    func photosNotReady() -> Components.Responses.MediaNotReady {
        .init(body: .applicationProblemJson(Self.problem(
            "media_not_ready", 503, "Immich isn't ready", detail: "Immich isn't stocked and set up yet.")))
    }

    var photosStatus: Schemas.PhotosStatus {
        guard let entry = photosEntry else {
            return Schemas.PhotosStatus(
                state: .unavailable, stateReason: "Immich is not stocked", runtime: ._empty_, serverUrls: [],
                setup: .init(done: false), upgrade: .init(), models: false, containers: [], memoryBytes: 0)
        }
        let volume = state.volumes.first { $0.id == entry.volumeId }
        let online = volume?.state != .offline
        let root = volume?.kind == ._internal ? "/Users/Shared/SnugHarbor/Media" : "\(volume?.mountPoint ?? "/Volumes/Media")/SnugHarbor/Media"
        let service = state.services.first { $0.id == .immich }
        let running = online && service?.state == .running
        let urls = state.lan.urls.compactMap { URL(string: $0)?.host() }.map { "http://\($0):2283" }
        let parts = ["immich-postgres", "immich-valkey", "immich-machine-learning", "immich-server"]
        return Schemas.PhotosStatus(
            state: running ? .running : online ? (service?.state ?? .stopped) : .unavailable,
            stateReason: online ? service?.stateReason : "The media drive is offline",
            runtime: running ? .running : .stopped, runtimeVersion: "1.7.1",
            runtimePackage: "\(volume?.mountPoint ?? "/Volumes/Media")/SnugHarbor/runtimes/runtime-container/container-1.7.1-installer-signed.pkg",
            runtimeInstalled: photos.runtimeInstalled, stockId: entry.id, version: photos.rolledBack?.to ?? entry.version, serverUrls: urls,
            library: online ? "\(root)/Photos" : nil, libraryBytes: online ? 184_300_000_000 : nil,
            drive: volume.map {
                .init(volumeId: $0.id, name: $0.name, online: online, capacityBytes: $0.capacityBytes, freeBytes: $0.freeBytes)
            },
            setup: .init(done: true, at: Date().addingTimeInterval(-6 * 86400), adminEmail: "restock@restock.local"),
            upgrade: .init(pending: photos.pending, rolledBack: photos.rolledBack),
            models: true, mapStyle: running ? "\(state.lan.urls.first ?? "http://harbor.local/")api/v1/maps/styles/light.json" : nil,
            timeMachine: .init(
                state: .noDestination, excluded: [],
                message: "Time Machine isn't set up, so your photos and Immich's database aren't backed up.", checkedAt: Date()),
            containers: parts.map { .init(name: $0, state: running ? "running" : "stopped") },
            memoryBytes: 6_300_000_000)
    }

    /// Stocks Immich on the media drive, for tests and previews: the fixture has Jellyfin but not Immich.
    public func stockPhotos(runtimeInstalled: String? = "1.7.1") {
        photos.runtimeInstalled = runtimeInstalled
        guard photosEntry == nil, var entry = state.stock.first(where: { $0.itemId == "jellyfin" }) else { return }
        entry.id = "stk_01JEB7Q4M2JF8YFNM4V8QDW3KF"
        entry.itemId = "immich"
        entry.title = "Immich photo server"
        entry.version = "3.4.2"
        state.stock.append(entry)
        if let i = state.services.firstIndex(where: { $0.id == .immich }) {
            state.services[i].state = runtimeInstalled == nil ? .stopped : .running
            state.services[i].stateReason = nil
        }
    }

    public func getPhotos(_ input: Operations.GetPhotos.Input) async throws -> Operations.GetPhotos.Output {
        .ok(.init(body: .json(photosStatus)))
    }

    public func getPhotosAdmin(_ input: Operations.GetPhotosAdmin.Input) async throws -> Operations.GetPhotosAdmin.Output {
        guard photosStatus.state == .running else { return .serviceUnavailable(photosNotReady()) }
        return .ok(.init(body: .json(.init(username: "restock@restock.local", password: "mock-admin-password"))))
    }

    public func approvePhotosUpgrade(_ input: Operations.ApprovePhotosUpgrade.Input) async throws -> Operations.ApprovePhotosUpgrade.Output {
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        if photos.pending?.to == body.version {
            photos.pending = nil
        } else if photos.rolledBack?.from == body.version {
            photos.rolledBack = nil
        } else {
            return .conflict(Self.conflict(Self.problem(
                "media_no_upgrade", 409, "Nothing to approve", detail: "No Immich \(body.version) is waiting for approval.")))
        }
        return .ok(.init(body: .json(photosStatus)))
    }

    public func rollBackPhotos(_ input: Operations.RollBackPhotos.Input) async throws -> Operations.RollBackPhotos.Output {
        .conflict(Self.conflict(Self.problem(
            "media_no_backup", 409, "No backup", detail: "There's no earlier Immich version to go back to.")))
    }
}
