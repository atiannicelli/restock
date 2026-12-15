import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

@MainActor
@Suite struct StoreTests {
    @Test func refreshLoadsEverything() async throws {
        let store = try await connectedStore()
        #expect(store.connection == .connected)
        #expect(store.system != nil)
        #expect(!store.stores.isEmpty)
        #expect(store.docks.count == 3)
        #expect(store.dock(id: storesDock)?.primary == true)
        #expect(store.lan != nil && store.lanSettings != nil)
        #expect(store.manifestRevision == 1)
        #expect(!store.needsSetup)
    }

    @Test func freshServerNeedsSetup() async throws {
        let store = try await connectedStore(fresh: true)
        #expect(store.needsSetup)
        #expect(store.stores.isEmpty)
        await store.completeSetup()
        #expect(store.lastError == nil)
        #expect(!store.needsSetup)
    }

    @Test func setupIsOfferedOnceALateDaemonAnswers() async throws {
        let store = HarborStore(api: try MockAdminAPI.fixture(fresh: true, options: .frozen), helper: FakePrivilegedHelper())
        #expect(!store.needsSetup)
        let waiting = Task { await store.needsSetupOnceConnected(poll: .milliseconds(10)) }
        try await Task.sleep(for: .milliseconds(50))
        await store.refresh()
        #expect(await waiting.value)
        #expect(await (try connectedStore()).needsSetupOnceConnected() == false)
    }

    @Test func unreachableDaemonIsReported() async {
        let store = HarborStore(api: AdminAPI.client(socketPath: "/tmp/harbor-missing-\(UUID().uuidString).sock"), helper: FakePrivilegedHelper())
        await store.refresh()
        guard case .unreachable = store.connection else {
            Issue.record("expected unreachable, got \(store.connection)")
            return
        }
    }

    @Test func adoptingAPreparedDockSkipsTheHelper() async throws {
        let helper = FakePrivilegedHelper()
        let store = try await connectedStore(fresh: true, helper: helper)
        let stores = try #require(store.dock(id: storesDock))
        #expect(!stores.adopted)
        await store.adoptDock(stores, primary: true)
        #expect(store.lastError == nil)
        #expect(store.dock(id: storesDock)?.adopted == true)
        #expect(helper.calls.isEmpty)
    }

    @Test func adoptingADockThatIgnoresOwnershipAsksTheHelperFirst() async throws {
        let helper = FakePrivilegedHelper()
        let store = try await connectedStore(fresh: true, helper: helper)
        var stores = try #require(store.dock(id: storesDock))
        stores.issues = [.ownershipDisabled]
        await store.adoptDock(stores, primary: true)
        #expect(helper.calls == [.prepareDock("/Volumes/Stores")])
        #expect(store.lastError == nil)
        #expect(store.dock(id: storesDock)?.adopted == true)
    }

    @Test func aHelperFailureStopsTheAdoption() async throws {
        let helper = FakePrivilegedHelper(failure: "/Volumes/Travel SSD is formatted as exfat. Erase it as APFS to use it for Snug Harbor.")
        let store = try await connectedStore(fresh: true, helper: helper)
        let travel = try #require(store.docks.first { $0.name == "Travel SSD" })
        await store.adoptDock(travel, primary: false)
        #expect(helper.calls == [.prepareDock("/Volumes/Travel SSD")])
        #expect(store.lastError == helper.failure)
        #expect(store.dock(id: travel.id)?.adopted == false)
    }

    @Test func aHelperFailureAboutFullDiskAccessOffersTheSetting() async throws {
        let message = "macOS won't let Snug Harbor write to /Volumes/Travel SSD until Snug Harbor has Full Disk Access."
        let helper = FakePrivilegedHelper(error: PrivilegedHelperError.needsFullDiskAccess(message))
        let store = try await connectedStore(fresh: true, helper: helper)
        let travel = try #require(store.docks.first { $0.name == "Travel SSD" })
        await store.adoptDock(travel, primary: false)
        #expect(store.lastError == message)
        #expect(store.lastErrorNeedsFullDiskAccess)
        store.dismissError()
        #expect(store.lastError == nil)
        #expect(!store.lastErrorNeedsFullDiskAccess)
    }

    @Test func sharingToggleUpdatesLanState() async throws {
        let store = try await connectedStore()
        #expect(store.lan?.sharing == false)
        await store.setSharing(true)
        #expect(store.lan?.sharing == true)
        await store.setSharing(false)
        #expect(store.lan?.sharing == false)
    }

    @Test func resupplyNowQueuesAJob() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stores.first { store.job(for: $0) == nil && !$0.schedule.paused && $0.state == .ready })
        await store.resupplyNow(entry, force: true)
        #expect(store.lastError == nil)
        #expect(store.job(for: entry) != nil)
    }

    @Test func scheduleOverrideAndReset() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stores.first)
        await store.setSchedule(entry, .init(kind: .interval, every: "P14D"))
        let overridden = try #require(store.stores.first { $0.id == entry.id }?.schedule)
        #expect(overridden.kind == .interval && overridden.every == "P14D" && overridden.source == .user)
        await store.setSchedule(entry, nil)
        #expect(store.lastError == nil)
        #expect(store.stores.first { $0.id == entry.id }?.schedule.source == .manifest)
    }

    @Test func invalidDockPatchIsATyped422() async throws {
        let store = try await connectedStore()
        let error = await #expect(throws: APIError.self) {
            try await APIError.unwrap(store.api.updateDock(
                path: .init(dockId: internalDock), body: .json(.init(reserveOverrideBytes: .case1(-1)))
            )) { try $0.ok.body.json }
        }
        #expect(error?.status == 422 && error?.code == "invalid_params")
    }

    @Test func listsFilterByItemAndSeaworthyLevel() async throws {
        let store = try await connectedStore()
        let all = try await APIError.unwrap(store.api.listJobs()) { try $0.ok.body.json.jobs }
        let supplyId = try #require(all.first?.supplyId)
        let jobs = try await APIError.unwrap(store.api.listJobs(query: .init(supplyId: supplyId))) { try $0.ok.body.json.jobs }
        #expect(!jobs.isEmpty && jobs.allSatisfy { $0.supplyId == supplyId })
        #expect(jobs.count < all.count)

        await store.runSeaworthy(.quick)
        let runs = try await APIError.unwrap(store.api.listSeaworthyRuns(query: .init(level: .quick))) { try $0.ok.body.json.runs }
        let quick = try #require(runs.first)
        #expect(runs.allSatisfy { $0.level == .quick })
        #expect(quick.checks.contains { $0.id == "server.fixed_address" && $0.result == .pass })
        let error = await #expect(throws: APIError.self) {
            try await APIError.unwrap(store.api.continueSeaworthyRun(path: .init(runId: quick.id))) { try $0.accepted.body.json }
        }
        #expect(error?.code == "seaworthy_finished")
    }

    @Test func pauseEntry() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stores.first)
        await store.setPaused(entry, true)
        #expect(store.stores.first { $0.id == entry.id }?.schedule.paused == true)
        await store.setPaused(entry, false)
        #expect(store.stores.first { $0.id == entry.id }?.schedule.paused == false)
    }
}
