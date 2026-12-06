import Foundation
import RestockAPI
import RestockKit
import RestockMock
import Testing

@MainActor
@Suite struct PlanModelTests {
    private func plan(kit id: String, on volumeId: String) async throws -> (RestockStore, PlanModel) {
        let store = try await connectedStore()
        let catalog = await loadedCatalog(store)
        let kit = try #require(catalog.kits.first { $0.id == id })
        let model = PlanModel(store: store)
        await model.create(CatalogModel.kitRequest(kit, region: usRegion, volumeId: volumeId))
        return (store, model)
    }

    @Test func redPlanIsBlockedUntilOverrideAndAcknowledgement() async throws {
        let (store, model) = try await plan(kit: "community-2tb", on: internalVolume)
        let plan = try #require(model.plan)
        #expect(model.phase == .ready)
        #expect(plan.fit == .red)
        #expect(plan.acknowledgement.reasons.first == .overrideStorage)
        #expect(plan.acknowledgement.text == "I understand this may fill the drive")
        #expect(try #require(plan.volumes.first { $0.volumeId == internalVolume }).headroomBytes < 0)
        #expect(model.needsOverride)
        #expect(model.hardBlockers.isEmpty)
        #expect(!model.showsAcknowledgement)
        #expect(!model.suggestions(for: internalVolume).isEmpty)
        #expect(model.applyBlockedReason == "This won't fit. Pick a suggestion or choose to stock anyway.")
        #expect(await model.apply() == false)

        model.overrideChosen = true
        #expect(model.showsAcknowledgement)
        #expect(!model.canApply)
        model.acknowledgementInput = "I understand"
        #expect(model.applyBlockedReason == "Type the confirmation to continue.")

        model.acknowledgementInput = "  \(plan.acknowledgement.text)\n"
        #expect(model.canApply)
        let stockBefore = store.stock.count
        #expect(await model.apply())
        #expect(model.phase == .applied)
        #expect(!model.appliedJobs.isEmpty)
        #expect(store.stock.count > stockBefore)
    }

    @Test func greenPlanNeedsNoOverride() async throws {
        let (_, model) = try await plan(kit: "archive-8tb", on: stockpileVolume)
        let plan = try #require(model.plan)
        #expect(plan.fit != .red)
        #expect(!model.needsOverride)
        for volume in plan.volumes {
            #expect(volume.availableBytes == volume.freeBytes + volume.restockUsedBytes)
            #expect(volume.headroomBytes == volume.availableBytes - volume.peakBytes - volume.reserveBytes)
            #expect(volume.headroomBytes >= 0)
        }
        if plan.acknowledgement.required {
            #expect(model.showsAcknowledgement)
            model.acknowledgementInput = plan.acknowledgement.text
        }
        #expect(model.canApply)
        #expect(await model.apply())
    }

    @Test func acceptingSuggestionsShrinksTheShortfall() async throws {
        let (_, model) = try await plan(kit: "community-2tb", on: internalVolume)
        let before = try #require(model.plan?.volumes.first { $0.volumeId == internalVolume })
        let suggestion = try #require(model.suggestions(for: internalVolume).first)
        await model.accept(suggestion)
        #expect(model.actionError == nil)
        let after = try #require(model.plan?.volumes.first { $0.volumeId == internalVolume })
        #expect(after.peakBytes < before.peakBytes)
    }

    @Test func staleAndDiscardedPlansCannotApply() async throws {
        let (_, model) = try await plan(kit: "archive-8tb", on: stockpileVolume)
        model.markStale("The stock list changed.")
        #expect(!model.canApply)
        await model.discard()
        #expect(await model.apply() == false)
    }
}
