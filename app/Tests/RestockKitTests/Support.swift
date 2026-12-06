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
