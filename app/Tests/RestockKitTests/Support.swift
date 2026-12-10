import Foundation
import RestockAPI
import RestockKit
import RestockMock

let internalVolume = "0b6f3a52-6c1e-4f1d-9a77-2f1c3e5d7a10"
let stockpileVolume = "6f1c2d4e-8b1a-4c3e-9d5f-0a1b2c3d4e5f"
let usRegion = Schemas.Region(id: "us", name: "United States", bbox: [-125, 24, -66, 50])

@MainActor
func connectedStore(fresh: Bool = false, helper: any PrivilegedHelper = FakePrivilegedHelper()) async throws -> RestockStore {
    let store = RestockStore(api: try MockAdminAPI.fixture(fresh: fresh, options: .frozen), helper: helper)
    await store.refresh()
    return store
}

@MainActor
func loadedCatalog(_ store: RestockStore) async -> CatalogModel {
    let catalog = CatalogModel(store: store)
    await catalog.load()
    return catalog
}

@MainActor
func daemonController(
    _ status: DaemonStatus = .enabled,
    helperStatus: DaemonStatus? = nil,
    helper: any PrivilegedHelper = FakePrivilegedHelper(),
    bundleProblem: DaemonBundleProblem? = nil,
    defaults: UserDefaults
) -> DaemonController {
    DaemonController(
        service: FakeDaemonService(status: status),
        helperService: FakeDaemonService(status: helperStatus ?? status),
        helper: helper,
        bundleProblem: bundleProblem,
        defaults: defaults
    )
}

func scratchDefaults(_ name: String = #function) -> UserDefaults {
    let suite = "restock-tests-\(name)"
    let defaults = UserDefaults(suiteName: suite)!
    defaults.removePersistentDomain(forName: suite)
    return defaults
}

@MainActor
final class Flag {
    var value = false
}

/// A helper whose `prepareService` waits until `open()` and then fails with `error`.
final class GatedHelper: PrivilegedHelper, @unchecked Sendable {
    private let lock = NSLock()
    private var gate: CheckedContinuation<Void, Never>?
    private var opened = false
    let error: any Error

    init(error: any Error) {
        self.error = error
    }

    var waiting: Bool { lock.withLock { gate != nil } }

    func open() {
        let gate = lock.withLock {
            opened = true
            defer { self.gate = nil }
            return self.gate
        }
        gate?.resume()
    }

    func prepareService() async throws {
        await withCheckedContinuation { continuation in
            let resumeNow = lock.withLock {
                if opened { return true }
                gate = continuation
                return false
            }
            if resumeNow { continuation.resume() }
        }
        throw error
    }

    func prepareVolume(mountPoint: String) async throws {}

    func installContainerRuntime(package path: String) async throws {}

    func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws {}
}
