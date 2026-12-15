import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

@MainActor
@Suite struct StowPlanModelTests {
    private func stowPlan(loadout id: String, on dockId: String) async throws -> (HarborStore, StowPlanModel) {
        let store = try await connectedStore()
        let manifest = await loadedManifest(store)
        let loadout = try #require(manifest.loadouts.first { $0.id == id })
        let model = StowPlanModel(store: store)
        await model.create(ManifestModel.loadoutRequest(loadout, region: usRegion, dockId: dockId))
        return (store, model)
    }

    @Test func redStowPlanIsBlockedUntilOverrideAndAcknowledgement() async throws {
        let (store, model) = try await stowPlan(loadout: "community-2tb", on: internalDock)
        let stowPlan = try #require(model.stowPlan)
        #expect(model.phase == .ready)
        #expect(stowPlan.fit == .red)
        #expect(stowPlan.acknowledgement.reasons.first == .overrideStorage)
        #expect(stowPlan.acknowledgement.text == "I understand this may fill the drive")
        #expect(try #require(stowPlan.docks.first { $0.dockId == internalDock }).headroomBytes < 0)
        #expect(model.needsOverride)
        #expect(model.hardBlockers.isEmpty)
        #expect(!model.showsAcknowledgement)
        #expect(!model.suggestions(for: internalDock).isEmpty)
        #expect(model.applyBlockedReason == "This won't fit. Pick a suggestion or choose to stow anyway.")
        #expect(await model.apply() == false)

        model.overrideChosen = true
        #expect(model.showsAcknowledgement)
        #expect(!model.canApply)
        model.acknowledgementInput = "I understand"
        #expect(model.applyBlockedReason == "Type the confirmation to continue.")

        model.acknowledgementInput = "  \(stowPlan.acknowledgement.text)\n"
        #expect(model.canApply)
        let storeBefore = store.stores.count
        #expect(await model.apply())
        #expect(model.phase == .applied)
        #expect(!model.appliedJobs.isEmpty)
        #expect(store.stores.count > storeBefore)
    }

    @Test func greenStowPlanNeedsNoOverride() async throws {
        let (_, model) = try await stowPlan(loadout: "archive-8tb", on: storesDock)
        let stowPlan = try #require(model.stowPlan)
        #expect(stowPlan.fit != .red)
        #expect(!model.needsOverride)
        for dock in stowPlan.docks {
            #expect(dock.availableBytes == dock.freeBytes + dock.storesUsedBytes)
            #expect(dock.headroomBytes == dock.availableBytes - dock.peakBytes - dock.reserveBytes)
            #expect(dock.headroomBytes >= 0)
        }
        if stowPlan.acknowledgement.required {
            #expect(model.showsAcknowledgement)
            model.acknowledgementInput = stowPlan.acknowledgement.text
        }
        #expect(model.canApply)
        #expect(await model.apply())
    }

    @Test func acceptingSuggestionsShrinksTheShortfall() async throws {
        let (_, model) = try await stowPlan(loadout: "community-2tb", on: internalDock)
        let before = try #require(model.stowPlan?.docks.first { $0.dockId == internalDock })
        let suggestion = try #require(model.suggestions(for: internalDock).first)
        await model.accept(suggestion)
        #expect(model.actionError == nil)
        let after = try #require(model.stowPlan?.docks.first { $0.dockId == internalDock })
        #expect(after.peakBytes < before.peakBytes)
    }

    @Test func staleAndDiscardedStowPlansCannotApply() async throws {
        let (_, model) = try await stowPlan(loadout: "archive-8tb", on: storesDock)
        model.markStale("The store list changed.")
        #expect(!model.canApply)
        await model.discard()
        #expect(await model.apply() == false)
    }
}
