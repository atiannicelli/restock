import Foundation
import RestockAPI
import RestockKit
import RestockMock
import Testing

@MainActor
@Suite struct StoreTests {
    @Test func refreshLoadsEverything() async throws {
        let store = try await connectedStore()
        #expect(store.connection == .connected)
        #expect(store.system != nil)
        #expect(!store.stock.isEmpty)
        #expect(store.volumes.count == 3)
        #expect(store.volume(id: stockpileVolume)?.primary == true)
        #expect(store.lan != nil && store.lanSettings != nil)
        #expect(store.catalogRevision == 1)
        #expect(!store.needsSetup)
    }

    @Test func freshServerNeedsSetup() async throws {
        let store = try await connectedStore(fresh: true)
        #expect(store.needsSetup)
        #expect(store.stock.isEmpty)
        await store.completeSetup()
        #expect(store.lastError == nil)
        #expect(!store.needsSetup)
    }

    @Test func unreachableDaemonIsReported() async {
        let store = RestockStore(api: AdminAPI.client(socketPath: "/tmp/restock-missing-\(UUID().uuidString).sock"))
        await store.refresh()
        guard case .unreachable = store.connection else {
            Issue.record("expected unreachable, got \(store.connection)")
            return
        }
    }

    @Test func sharingToggleUpdatesLanState() async throws {
        let store = try await connectedStore()
        #expect(store.lan?.sharing == false)
        await store.setSharing(true)
        #expect(store.lan?.sharing == true)
        await store.setSharing(false)
        #expect(store.lan?.sharing == false)
    }

    @Test func restockNowQueuesAJob() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stock.first { store.job(for: $0) == nil && !$0.schedule.paused && $0.state == .ready })
        await store.restockNow(entry, force: true)
        #expect(store.lastError == nil)
        #expect(store.job(for: entry) != nil)
    }

    @Test func scheduleOverrideAndReset() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stock.first)
        await store.setSchedule(entry, .init(kind: .interval, every: "P14D"))
        let overridden = try #require(store.stock.first { $0.id == entry.id }?.schedule)
        #expect(overridden.kind == .interval && overridden.every == "P14D" && overridden.source == .user)
        await store.setSchedule(entry, nil)
        #expect(store.lastError == nil)
        #expect(store.stock.first { $0.id == entry.id }?.schedule.source == .catalog)
    }

    @Test func pauseEntry() async throws {
        let store = try await connectedStore()
        let entry = try #require(store.stock.first)
        await store.setPaused(entry, true)
        #expect(store.stock.first { $0.id == entry.id }?.schedule.paused == true)
        await store.setPaused(entry, false)
        #expect(store.stock.first { $0.id == entry.id }?.schedule.paused == false)
    }
}
