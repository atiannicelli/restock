import Foundation
import RestockAPI
import RestockKit
import RestockMock
import Testing

@MainActor
@Suite struct OnboardingTests {
    private func onboarding(daemon status: DaemonStatus = .enabled, _ name: String = #function) async throws -> OnboardingModel {
        let store = try await connectedStore(fresh: true)
        let defaults = scratchDefaults(name)
        return OnboardingModel(
            store: store,
            daemon: DaemonController(service: FakeDaemonService(status: status), defaults: defaults),
            catalog: CatalogModel(store: store),
            defaults: defaults
        )
    }

    @Test func checklistCoversTheServerChecks() async throws {
        let model = try await onboarding()
        model.step = .checklist
        await model.runChecks()
        #expect(!model.checking)
        let ids = model.checklist.map(\.id)
        #expect(ids.contains("background_item"))
        #expect(ids.last == "fixed_address")
        #expect(ids.count > 3)
        #expect(model.canContinue)
    }

    @Test func fixedAddressConfirmationPasses() async throws {
        let model = try await onboarding()
        var item = try #require(model.checklist.first { $0.id == "fixed_address" })
        #expect(item.result == .warn && item.fix == .confirm)
        await model.applyFix(item)
        item = try #require(model.checklist.first { $0.id == "fixed_address" })
        #expect(item.result == .pass && item.fix == nil)
    }

    @Test func backgroundItemFollowsTheAppsView() async throws {
        let pending = try await onboarding(daemon: .requiresApproval)
        let item = try #require(pending.checklist.first { $0.id == "background_item" })
        #expect(item.result == .fail && item.fix == .backgroundItem)

        let enabled = try await onboarding(daemon: .enabled)
        #expect(enabled.checklist.first { $0.id == "background_item" }?.result == .pass)
    }

    @Test func daemonStepWaitsForApproval() async throws {
        let model = try await onboarding(daemon: .notRegistered)
        model.step = .daemon
        #expect(!model.canContinue)
        await model.installDaemon()
        #expect(model.daemon.status == .enabled)
        #expect(model.canContinue)
    }

    @Test func kitStepLoadsKitsAndNeedsARegion() async throws {
        let model = try await onboarding()
        model.step = .checklist
        await model.runChecks()
        await model.next()
        #expect(model.step == .kit)
        #expect(model.catalog.kits.count == 4)
        #expect(model.kitVolumeId != nil)
        #expect(!model.canContinue)

        model.selectedKitId = try #require(model.recommendedKitId)
        #expect(model.kitNeedsRegion)
        #expect(!model.canContinue)
        model.region = usRegion
        #expect(model.canContinue)

        await model.next()
        #expect(model.step == .plan)
        let plan = try #require(model.plan)
        #expect(plan.phase == .ready)
        #expect(!model.canContinue)
    }

    @Test func backDoesNotLeaveDone() async throws {
        let model = try await onboarding()
        model.step = .kit
        model.back()
        #expect(model.step == .checklist)
        model.step = .done
        model.back()
        #expect(model.step == .done)
    }
}

@MainActor
@Suite struct DaemonTests {
    @Test func installRecordsVersionAndOpensSettingsWhenApprovalNeeded() async {
        let service = FakeDaemonService(status: .notRegistered)
        service.statusAfterRegister = .requiresApproval
        let controller = DaemonController(service: service, defaults: scratchDefaults())
        controller.install(appVersion: "1.0")
        #expect(controller.status == .requiresApproval)
        #expect(service.openedSettings)
    }

    @Test func reconcileRestartsOnlyAfterAnUpdate() async throws {
        let store = try await connectedStore()
        let defaults = scratchDefaults()
        let controller = DaemonController(service: FakeDaemonService(status: .enabled), defaults: defaults)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
        #expect(await controller.reconcile(appVersion: "1.1", store: store) == true)
        #expect(store.lastError == nil)
    }

    @Test func reconcileSkipsWhenNotEnabled() async throws {
        let store = try await connectedStore()
        let defaults = scratchDefaults()
        defaults.set("0.9", forKey: "daemon.registeredVersion")
        let controller = DaemonController(service: FakeDaemonService(status: .requiresApproval), defaults: defaults)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
    }

    @Test func uninstallUnregisters() async {
        let controller = DaemonController(service: FakeDaemonService(status: .enabled), defaults: scratchDefaults())
        await controller.uninstall()
        #expect(controller.status == .notRegistered)
        #expect(controller.error == nil)
    }
}
