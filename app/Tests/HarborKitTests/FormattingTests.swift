import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

@Suite struct ISODurationTests {
    @Test(arguments: [
        ("P1D", ISODuration(days: 1)),
        ("P2W", ISODuration(weeks: 2)),
        ("P1Y2M3DT4H5M", ISODuration(years: 1, months: 2, days: 3, hours: 4, minutes: 5)),
        ("PT6H", ISODuration(hours: 6)),
        ("PT30M", ISODuration(minutes: 30)),
    ])
    func parsesAndRoundTrips(text: String, expected: ISODuration) throws {
        let parsed = try #require(ISODuration(text))
        #expect(parsed == expected)
        #expect(parsed.isoString == text)
    }

    @Test(arguments: ["", "P", "1D", "PT1D", "P1H", "P1", "PXD"])
    func rejectsInvalid(text: String) {
        #expect(ISODuration(text) == nil)
    }

    @Test func monthsAndMinutesAreDistinguished() throws {
        #expect(try #require(ISODuration("P1M")).months == 1)
        #expect(try #require(ISODuration("PT1M")).minutes == 1)
    }

    @Test func phrases() {
        #expect(ISODuration.everyPhrase("P1D") == "daily")
        #expect(ISODuration.everyPhrase("P7D") == "weekly")
        #expect(ISODuration.everyPhrase("P1M") == "monthly")
        #expect(ISODuration.everyPhrase("PT6H") == "every 6 hours")
        #expect(ISODuration.everyPhrase("P3M") == "every 3 months")
        #expect(ISODuration(days: 1, hours: 1).description == "1 day 1 hour")
    }
}

@MainActor
@Suite struct ShareAddressTests {
    @Test func addressesFromTheMockAreDeduplicated() async throws {
        let store = try await connectedStore()
        let addresses = ShareAddresses(try #require(store.lan))
        #expect(addresses.bonjour == "http://harbor.local/")
        #expect(addresses.ip == ["http://192.168.1.20/"])
        #expect(addresses.qrTarget == "http://192.168.1.20/")
    }

    @Test func qrCodeRenders() throws {
        let image = try #require(QRCode.image(for: "http://192.168.1.20/", scale: 4))
        #expect(image.width == image.height)
        #expect(image.width >= 21 * 4)
    }
}

@MainActor
@Suite struct ManifestModelTests {
    @Test func picksBuildAStowPlanRequest() async throws {
        let store = try await connectedStore()
        let manifest = await loadedManifest(store)
        #expect(!manifest.categories.isEmpty)
        let maps = try #require(manifest.supplies.first { manifest.needsRegion($0) })
        let book = try #require(manifest.supplies.first { !manifest.needsRegion($0) && !manifest.isStowed($0) && $0.status.available })
        manifest.pick(maps, region: usRegion)
        manifest.pick(book)
        manifest.targetDockId = storesDock
        #expect(manifest.isPicked(book.id))
        #expect(manifest.approxPickedBytes > 0)
        let request = manifest.stowPlanRequest()
        let adds = (request.changes ?? []).compactMap { change -> Schemas.AddChange? in
            if case .add(let add) = change { add } else { nil }
        }
        #expect(adds.count == 2)
        #expect(adds.allSatisfy { $0.dockId == storesDock })
        #expect(adds.first { $0.supplyId == maps.id }?.params?.region?.id == "us")
        manifest.unpick(book.id)
        #expect(manifest.picks.map(\.supplyId) == [maps.id])
    }

    @Test func searchAndCategoryFilter() async throws {
        let store = try await connectedStore()
        let manifest = await loadedManifest(store)
        manifest.category = .medical
        #expect(!manifest.filteredSupplies.isEmpty)
        #expect(manifest.filteredSupplies.allSatisfy { $0.category == .medical })
        manifest.category = nil
        manifest.search = "wikipedia"
        #expect(!manifest.filteredSupplies.isEmpty)
        #expect(manifest.filteredSupplies.allSatisfy { $0.title.lowercased().contains("wikipedia") || $0.summary.lowercased().contains("wikipedia") || ($0.tags ?? []).contains { $0.contains("wikipedia") } })
    }

    @Test func regionSearch() async throws {
        let store = try await connectedStore()
        let manifest = await loadedManifest(store)
        let results = await manifest.searchRegions("united")
        #expect(!results.isEmpty)
    }

    @Test func movingCardsLeftAndRightStagesAddsAndRemovals() async throws {
        let store = try await connectedStore()
        let manifest = await loadedManifest(store)
        let stowed = try #require(manifest.supplies.first { manifest.isStowed($0) })
        let unstowed = try #require(manifest.supplies.first { !manifest.isStowed($0) && !manifest.needsRegion($0) && $0.status.available })

        #expect(manifest.isOnRight(stowed))
        #expect(!manifest.isOnRight(unstowed))
        #expect(!manifest.hasPendingChanges)

        // Move stowed card left -> staged for removal, appears in leftSupplies.
        manifest.moveLeft(stowed)
        #expect(!manifest.isOnRight(stowed))
        #expect(manifest.isMarkedForRemoval(stowed.id))
        #expect(manifest.leftSupplies.contains { $0.id == stowed.id })
        #expect(manifest.approxRemovalBytes > 0)

        // Move unstowed card right -> staged to add, appears in rightSupplies.
        manifest.moveRight(unstowed)
        #expect(manifest.isOnRight(unstowed))
        #expect(manifest.isPicked(unstowed.id))
        #expect(manifest.rightSupplies.contains { $0.id == unstowed.id })

        // Combined stow plan contains both the removal(s) and the addition.
        let req = manifest.stowPlanRequest()
        let removes = (req.changes ?? []).compactMap { change -> Schemas.RemoveChange? in
            if case .remove(let r) = change { r } else { nil }
        }
        let adds = (req.changes ?? []).compactMap { change -> Schemas.AddChange? in
            if case .add(let a) = change { a } else { nil }
        }
        #expect(removes.map(\.storeId) == stowed.status.storeIds)
        #expect(adds.map(\.supplyId) == [unstowed.id])

        // Moving them back cancels both pending changes cleanly.
        manifest.moveRight(stowed)
        manifest.moveLeft(unstowed)
        #expect(manifest.isOnRight(stowed))
        #expect(!manifest.isOnRight(unstowed))
        #expect(!manifest.hasPendingChanges)
    }
}
