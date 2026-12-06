import Foundation
import RestockAPI
import RestockKit
import RestockMock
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
        #expect(addresses.bonjour == "http://restock.local/")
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
@Suite struct CatalogModelTests {
    @Test func picksBuildAPlanRequest() async throws {
        let store = try await connectedStore()
        let catalog = await loadedCatalog(store)
        #expect(!catalog.categories.isEmpty)
        let maps = try #require(catalog.items.first { catalog.needsRegion($0) })
        let book = try #require(catalog.items.first { !catalog.needsRegion($0) && !catalog.isStocked($0) && $0.status.available })
        catalog.pick(maps, region: usRegion)
        catalog.pick(book)
        catalog.targetVolumeId = stockpileVolume
        #expect(catalog.isPicked(book.id))
        #expect(catalog.approxPickedBytes > 0)
        let request = catalog.planRequest()
        let adds = (request.changes ?? []).compactMap { change -> Schemas.AddChange? in
            if case .add(let add) = change { add } else { nil }
        }
        #expect(adds.count == 2)
        #expect(adds.allSatisfy { $0.volumeId == stockpileVolume })
        #expect(adds.first { $0.itemId == maps.id }?.params?.region?.id == "us")
        catalog.unpick(book.id)
        #expect(catalog.picks.map(\.itemId) == [maps.id])
    }

    @Test func searchAndCategoryFilter() async throws {
        let store = try await connectedStore()
        let catalog = await loadedCatalog(store)
        catalog.category = .medical
        #expect(!catalog.filteredItems.isEmpty)
        #expect(catalog.filteredItems.allSatisfy { $0.category == .medical })
        catalog.category = nil
        catalog.search = "wikipedia"
        #expect(!catalog.filteredItems.isEmpty)
        #expect(catalog.filteredItems.allSatisfy { $0.title.lowercased().contains("wikipedia") || $0.summary.lowercased().contains("wikipedia") || ($0.tags ?? []).contains { $0.contains("wikipedia") } })
    }

    @Test func regionSearch() async throws {
        let store = try await connectedStore()
        let catalog = await loadedCatalog(store)
        let results = await catalog.searchRegions("united")
        #expect(!results.isEmpty)
    }
}
