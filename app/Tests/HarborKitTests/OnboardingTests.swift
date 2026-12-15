import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

@MainActor
@Suite struct OnboardingTests {
    private func onboarding(
        daemon status: DaemonStatus = .enabled, helper: FakePrivilegedHelper = FakePrivilegedHelper(),
        bundleProblem: DaemonBundleProblem? = nil, _ name: String = #function
    ) async throws -> OnboardingModel {
        let store = try await connectedStore(fresh: true)
        return OnboardingModel(
            store: store,
            daemon: daemonController(status, helper: helper, bundleProblem: bundleProblem, defaults: scratchDefaults(name)),
            manifest: ManifestModel(store: store)
        )
    }

    @Test func checklistCoversTheServerChecks() async throws {
        let model = try await onboarding()
        model.step = .checklist
        await model.runChecks()
        #expect(!model.checking)
        let ids = model.checklist.map(\.id)
        #expect(ids.contains("background_item"))
        #expect(ids.contains("server.fixed_address"))
        #expect(ids.count > 3)
        #expect(model.canContinue)
    }

    @Test func fixedAddressConfirmationIsRecordedByHarbord() async throws {
        let helper = FakePrivilegedHelper()
        let model = try await onboarding(helper: helper)
        #expect(model.store.lanSettings?.fixedAddressConfirmed == false)
        await model.runChecks()
        var item = try #require(model.checklist.first { $0.id == "server.fixed_address" })
        #expect(item.result == .warn)
        #expect(item.fix == .confirmFixedAddress(
            instructions: "Add a DHCP reservation for this Mac in your router, then confirm it."))

        await model.applyFix(item)
        #expect(model.fixError == nil)
        #expect(model.store.lanSettings?.fixedAddressConfirmed == true)
        #expect(model.store.lanSettings?.fixedAddressIpv4 == "192.168.1.20")
        item = try #require(model.checklist.first { $0.id == "server.fixed_address" })
        #expect(item.result == .pass && item.fix == nil)
        #expect(helper.calls.isEmpty)
    }

    @Test func homeNetworkIsMarkedThroughHarbord() async throws {
        let model = try await onboarding()
        var item = try #require(model.checklist.first { $0.id == "home_network" })
        #expect(item.result == .warn && item.fix == .markHomeNetwork)
        await model.applyFix(item)
        #expect(model.fixError == nil)
        #expect(model.store.lan?.network?.value1.home == true)
        item = try #require(model.checklist.first { $0.id == "home_network" })
        #expect(item.result == .pass && item.fix == nil)
    }

    @Test func backgroundItemFollowsTheAppsView() async throws {
        let pending = try await onboarding(daemon: .requiresApproval)
        let item = try #require(pending.checklist.first { $0.id == "background_item" })
        #expect(item.result == .fail && item.fix == .backgroundItem)

        let enabled = try await onboarding(daemon: .enabled)
        #expect(enabled.checklist.first { $0.id == "background_item" }?.result == .pass)
    }

    @Test func backgroundItemExplainsABundleProblemWithoutOfferingInstall() async throws {
        let notFound = try await onboarding(daemon: .notFound)
        #expect(notFound.checklist.first { $0.id == "background_item" }?.fix == .backgroundItem)

        let problem = DaemonBundleProblem.notInApplications(path: "/Volumes/SnugHarbor/SnugHarbor.app")
        let model = try await onboarding(daemon: .notFound, bundleProblem: problem)
        let item = try #require(model.checklist.first { $0.id == "background_item" })
        #expect(item.result == .fail && item.fix == nil)
        #expect(item.detail == problem.message)
    }

    @Test func daemonStepWaitsForApproval() async throws {
        let model = try await onboarding(daemon: .notRegistered)
        model.step = .daemon
        #expect(!model.canContinue)
        await model.installDaemon()
        #expect(model.daemon.status == .enabled)
        #expect(model.canContinue)
    }

    @Test func loadoutStepLoadsLoadoutsAndNeedsARegion() async throws {
        let model = try await onboarding()
        model.step = .checklist
        await model.runChecks()
        await model.next()
        #expect(model.step == .loadout)
        #expect(model.manifest.loadouts.count == 4)
        #expect(model.loadoutDockId != nil)
        #expect(!model.canContinue)

        let loadoutId = try #require(model.recommendedLoadoutId)
        model.selectedLoadoutId = loadoutId
        #expect(model.loadoutNeedsRegion)
        #expect(!model.canContinue)
        model.region = usRegion
        #expect(model.canContinue)

        await model.next()
        #expect(model.step == .stowPlan)
        let stowPlan = try #require(model.stowPlan)
        #expect(stowPlan.phase == .ready)
        #expect(!model.canContinue)
    }

    @Test func backDoesNotLeaveDone() async throws {
        let model = try await onboarding()
        model.step = .loadout
        model.back()
        #expect(model.step == .checklist)
        model.step = .done
        model.back()
        #expect(model.step == .done)
    }
}

@MainActor
@Suite struct DaemonTests {
    @Test func installPreparesTheServiceAccountBeforeRegisteringHarbord() async {
        let service = FakeDaemonService(status: .notRegistered)
        let helperService = FakeDaemonService(status: .notRegistered)
        let helper = FakePrivilegedHelper()
        let defaults = scratchDefaults()
        let controller = DaemonController(service: service, helperService: helperService, helper: helper, defaults: defaults)
        #expect(controller.status == .notRegistered)
        await controller.install(appVersion: "1.0")
        #expect(helperService.registerCount == 1)
        #expect(helper.calls == [.prepareService])
        #expect(service.registerCount == 1)
        #expect(controller.status == .enabled)
        #expect(controller.error == nil)
        #expect(defaults.string(forKey: "daemon.registeredVersion") == "1.0")
    }

    @Test func installStopsWhenTheHelperFails() async {
        let service = FakeDaemonService(status: .notRegistered)
        let helper = FakePrivilegedHelper(failure: "dscl failed")
        let controller = DaemonController(
            service: service, helperService: FakeDaemonService(status: .enabled), helper: helper, defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(service.registerCount == 0)
        #expect(controller.status == .notRegistered)
        #expect(controller.error == "dscl failed")
    }

    @Test func installWaitsForHelperApprovalThenCarriesOn() async {
        let service = FakeDaemonService(status: .notRegistered)
        let helperService = FakeDaemonService(status: .notRegistered)
        helperService.statusAfterRegister = .requiresApproval
        let helper = FakePrivilegedHelper()
        let controller = DaemonController(service: service, helperService: helperService, helper: helper, defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(controller.status == .requiresApproval)
        #expect(service.openedSettings)
        #expect(helper.calls.isEmpty)
        #expect(service.registerCount == 0)

        // The user approves in Login Items, then installs again.
        helperService.statusAfterRegister = .enabled
        try? helperService.register()
        await controller.install(appVersion: "1.0")
        #expect(helper.calls == [.prepareService])
        #expect(controller.status == .enabled)
    }

    @Test func theApprovalErrorFromRegisterIsNotAFailure() async {
        let service = FakeDaemonService(status: .notRegistered)
        let helperService = FakeDaemonService(status: .notRegistered)
        helperService.statusAfterRegister = .requiresApproval
        helperService.registerThrows = true
        let controller = DaemonController(service: service, helperService: helperService, helper: FakePrivilegedHelper(), defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(controller.error == nil)
        #expect(controller.status == .requiresApproval)
        #expect(service.openedSettings)

        helperService.statusAfterRegister = .notRegistered
        helperService.status = .notRegistered
        await controller.install(appVersion: "1.0")
        #expect(controller.error != nil)
    }

    @Test func installCarriesOnByItselfOnceTheHelperIsApproved() async {
        let service = FakeDaemonService(status: .notRegistered)
        let helperService = FakeDaemonService(status: .notRegistered)
        helperService.statusAfterRegister = .requiresApproval
        let helper = FakePrivilegedHelper()
        let controller = DaemonController(service: service, helperService: helperService, helper: helper, defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        let waiting = Task { await controller.finishAfterApproval(appVersion: "1.0", every: .milliseconds(5)) }
        try? await Task.sleep(for: .milliseconds(20))
        #expect(helper.calls.isEmpty)

        helperService.status = .enabled
        await waiting.value
        #expect(helper.calls == [.prepareService])
        #expect(service.registerCount == 1)
        #expect(controller.status == .enabled)
    }

    @Test func installOpensSettingsWhenHarbordNeedsApproval() async {
        let service = FakeDaemonService(status: .notRegistered)
        service.statusAfterRegister = .requiresApproval
        let controller = DaemonController(
            service: service, helperService: FakeDaemonService(status: .enabled), helper: FakePrivilegedHelper(),
            defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(controller.status == .requiresApproval)
        #expect(service.openedSettings)
    }

    // Recent macOS reports a bundled daemon that was never registered as not found rather than not registered.
    @Test func installRegistersDaemonsMacOSReportsAsNotFound() async {
        let service = FakeDaemonService(status: .notFound)
        let helperService = FakeDaemonService(status: .notFound)
        let helper = FakePrivilegedHelper()
        let controller = DaemonController(service: service, helperService: helperService, helper: helper, defaults: scratchDefaults())
        #expect(controller.status == .notFound)
        await controller.install(appVersion: "1.0")
        #expect(helperService.registerCount == 1)
        #expect(helper.calls == [.prepareService])
        #expect(service.registerCount == 1)
        #expect(controller.status == .enabled)
        #expect(controller.error == nil)
    }

    @Test func approvalFromNotFoundWaitsAndThenRegistersHarbord() async {
        let service = FakeDaemonService(status: .notFound)
        let helperService = FakeDaemonService(status: .notFound)
        helperService.statusAfterRegister = .requiresApproval
        helperService.registerThrows = true
        let helper = FakePrivilegedHelper()
        let controller = DaemonController(service: service, helperService: helperService, helper: helper, defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(controller.error == nil)
        #expect(controller.status == .requiresApproval)
        #expect(service.openedSettings)

        let waiting = Task { await controller.finishAfterApproval(appVersion: "1.0", every: .milliseconds(5)) }
        helperService.status = .enabled
        await waiting.value
        #expect(helper.calls == [.prepareService])
        #expect(service.registerCount == 1)
        #expect(controller.status == .enabled)
    }

    @Test func installSurfacesTheRegisterErrorFromNotFound() async {
        let service = FakeDaemonService(status: .notFound)
        let helperService = FakeDaemonService(status: .notFound)
        helperService.statusAfterRegister = .notFound
        helperService.registerThrows = true
        let controller = DaemonController(
            service: service, helperService: helperService, helper: FakePrivilegedHelper(), defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(helperService.registerCount == 1)
        #expect(service.registerCount == 0)
        #expect(controller.status == .notFound)
        #expect(controller.error != nil)
        #expect(!service.openedSettings)
    }

    @Test func installSaysSoWhenRegisteringChangesNothing() async {
        let helperService = FakeDaemonService(status: .notFound)
        helperService.statusAfterRegister = .notFound
        let controller = DaemonController(
            service: FakeDaemonService(status: .notFound), helperService: helperService, helper: FakePrivilegedHelper(),
            defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(helperService.registerCount == 1)
        #expect(controller.error?.contains("harbor-helper") == true)
    }

    @Test func installShowsProgressUntilTheHelperAnswers() async {
        let helper = GatedHelper(error: PrivilegedHelperError.noAnswer)
        let controller = DaemonController(
            service: FakeDaemonService(status: .notRegistered), helperService: FakeDaemonService(status: .notRegistered),
            helper: helper, defaults: scratchDefaults())
        let installing = Task { await controller.install(appVersion: "1.0") }
        while !helper.waiting { await Task.yield() }
        #expect(controller.progress == "Installing…")
        helper.open()
        await installing.value
        #expect(controller.progress == nil)
        #expect(controller.error == PrivilegedHelperError.noAnswer.errorDescription)
    }

    @Test func readsLaunchdsStateForAJobThatCantStart() {
        let output = """
        system/io.github.atiannicelli.snug-harbor.daemon = {
        \tactive count = 0
        \tpath = (submitted by smd.512)
        \ttype = LaunchDaemon
        \tstate = spawn scheduled

        \tprogram identifier = Contents/MacOS/harbord (mode: 1)
        \tparent bundle version = 11
        \truns = 22
        \tlast exit code = 78: EX_CONFIG

        \tendpoints = {
        \t\t"io.github.atiannicelli.snug-harbor.daemon" = {
        \t\t\tstate = active
        \t\t}
        \t}
        }
        """
        let job = LaunchdJob(launchctlPrint: output)
        #expect(job == LaunchdJob(state: "spawn scheduled", runs: 22, lastExitCode: 78))
        #expect(DaemonStall(.loaded(job)) == .cantStart(attempts: 22))
        #expect(DaemonStall(.loaded(job)).command == "sudo sfltool resetbtm")

        let running = LaunchdJob(launchctlPrint: "x = {\n\tstate = running\n\truns = 1\n\tpid = 412\n\tlast exit code = (never exited)\n}")
        #expect(running == LaunchdJob(state: "running", runs: 1, pid: 412))
        #expect(DaemonStall(.loaded(running)) == .running)
        #expect(DaemonStall(.loaded(LaunchdJob(state: "spawn scheduled", runs: 4, lastExitCode: 1))) == .keepsExiting(code: 1))
        #expect(DaemonStall(.notLoaded) == .notLoaded)
        #expect(DaemonStall(.unreadable) == .unknown)
    }

    @Test func aDaemonThatNeverAnswersIsDiagnosedAndClearedOnceItDoes() async {
        let probe = FakeDaemonJobProbe(.loaded(LaunchdJob(state: "spawn scheduled", runs: 22, lastExitCode: 78)))
        let controller = DaemonController(
            service: FakeDaemonService(status: .enabled), helperService: FakeDaemonService(status: .enabled),
            helper: FakePrivilegedHelper(), jobProbe: probe, defaults: scratchDefaults())
        let answering = Flag()
        let watching = Task { await controller.watchForAnswer(grace: .milliseconds(50), every: .milliseconds(5)) { answering.value } }
        defer { watching.cancel() }
        try? await Task.sleep(for: .milliseconds(20))
        #expect(controller.stall == nil)

        let clock = ContinuousClock()
        let deadline = clock.now + .seconds(5)
        while controller.stall == nil, clock.now < deadline { try? await Task.sleep(for: .milliseconds(5)) }
        #expect(controller.stall == .cantStart(attempts: 22))

        answering.value = true
        while controller.stall != nil, clock.now < deadline { try? await Task.sleep(for: .milliseconds(5)) }
        #expect(controller.stall == nil)
    }

    @Test func installRefusesWhenTheBundleCantInstall() async {
        let service = FakeDaemonService(status: .notFound)
        let helperService = FakeDaemonService(status: .notFound)
        let problem = DaemonBundleProblem.missingFiles(["harbord"])
        let controller = DaemonController(
            service: service, helperService: helperService, helper: FakePrivilegedHelper(), bundleProblem: problem,
            defaults: scratchDefaults())
        await controller.install(appVersion: "1.0")
        #expect(helperService.registerCount == 0)
        #expect(service.registerCount == 0)
        #expect(controller.error == problem.message)
    }

    @Test func bundleCheckFindsMissingFilesAndTemporaryLocations() throws {
        let app = FileManager.default.temporaryDirectory.appending(path: "harbor-bundle-\(UUID().uuidString)/SnugHarbor.app")
        defer { try? FileManager.default.removeItem(at: app.deletingLastPathComponent()) }
        for file in DaemonBundle.requiredFiles {
            let url = app.appending(path: file)
            try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try Data().write(to: url)
        }
        #expect(DaemonBundle(url: app).problem == nil)

        try FileManager.default.removeItem(at: app.appending(path: "Contents/MacOS/harbord"))
        #expect(DaemonBundle(url: app).problem == .missingFiles(["harbord"]))

        let dmg = URL(filePath: "/Volumes/SnugHarbor/SnugHarbor.app")
        #expect(DaemonBundle(url: dmg).problem == .notInApplications(path: dmg.path))
        let translocated = URL(filePath: "/private/var/folders/xy/abc/T/AppTranslocation/1234/d/SnugHarbor.app")
        #expect(DaemonBundle(url: translocated).problem == .notInApplications(path: translocated.path))
    }

    @Test func reconcileRegistersTheHelperForOlderInstalls() async throws {
        let store = try await connectedStore()
        let helperService = FakeDaemonService(status: .notRegistered)
        let controller = DaemonController(
            service: FakeDaemonService(status: .enabled), helperService: helperService, helper: FakePrivilegedHelper(),
            defaults: scratchDefaults())
        #expect(controller.status == .notRegistered)
        await controller.reconcile(appVersion: "1.0", store: store)
        #expect(helperService.registerCount == 1)
        #expect(controller.status == .enabled)
    }

    @Test func reconcileRestartsOnlyAfterAnUpdate() async throws {
        let store = try await connectedStore()
        let defaults = scratchDefaults()
        let controller = daemonController(defaults: defaults)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
        #expect(await controller.reconcile(appVersion: "1.1", store: store) == true)
        #expect(store.lastError == nil)
    }

    @Test func reconcilePreparesTheServiceFoldersAfterAnUpdate() async throws {
        let store = try await connectedStore()
        let defaults = scratchDefaults()
        let helper = FakePrivilegedHelper()
        let controller = DaemonController(
            service: FakeDaemonService(status: .enabled), helperService: FakeDaemonService(status: .enabled), helper: helper,
            defaults: defaults)
        await controller.reconcile(appVersion: "1.0", store: store)
        await controller.reconcile(appVersion: "1.0", store: store)
        #expect(helper.calls.isEmpty)
        await controller.reconcile(appVersion: "1.1", store: store)
        #expect(helper.calls == [.prepareService])
        #expect(controller.error == nil)

        helper.failure = "Snug Harbor's helper isn't answering."
        await controller.reconcile(appVersion: "1.2", store: store)
        #expect(controller.error == "Snug Harbor's helper isn't answering.")
    }

    @Test func reconcileSkipsWhenNotEnabled() async throws {
        let store = try await connectedStore()
        let defaults = scratchDefaults()
        defaults.set("0.9", forKey: "daemon.registeredVersion")
        let controller = daemonController(.requiresApproval, defaults: defaults)
        #expect(await controller.reconcile(appVersion: "1.0", store: store) == false)
    }

    @Test func uninstallUnregisters() async {
        let controller = daemonController(defaults: scratchDefaults())
        await controller.uninstall()
        #expect(controller.status == .notRegistered)
        #expect(controller.error == nil)
    }
}
