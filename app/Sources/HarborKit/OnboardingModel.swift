import Foundation
import Observation
import HarborAPI

/// First run: install harbord, choose drives, get the Mac ready to run unattended, pick a starter kit, and
/// review its storage plan before anything downloads.
@MainActor
@Observable
public final class OnboardingModel {
    public enum Step: Int, CaseIterable, Comparable, Sendable {
        case welcome, daemon, drives, checklist, kit, plan, done

        public static func < (lhs: Step, rhs: Step) -> Bool { lhs.rawValue < rhs.rawValue }

        public var title: String {
            switch self {
            case .welcome: "Welcome"
            case .daemon: "Background service"
            case .drives: "Drives"
            case .checklist: "Server readiness"
            case .kit: "Starter kit"
            case .plan: "Storage plan"
            case .done: "Done"
            }
        }
    }

    public struct ChecklistItem: Identifiable, Equatable, Sendable {
        public enum Result: Equatable, Sendable { case pass, warn, fail, unknown }
        public enum Fix: Equatable, Sendable {
            /// harbor-helper can apply it; `command` is the manual fallback.
            case automatic(Schemas.ReadinessCheck.FixActionPayload, command: String?)
            /// Register the daemon or open Login Items & Extensions.
            case backgroundItem
            /// The user reserves the address on the router, then harbord records it; `instructions` says how.
            case confirmFixedAddress(instructions: String?)
            /// Mark the current network as home so sharing can turn on by itself here.
            case markHomeNetwork
            case manual(command: String)
        }

        public var id: String
        public var title: String
        public var detail: String?
        public var result: Result
        public var fix: Fix?
    }

    public let store: HarborStore
    public let daemon: DaemonController
    public let catalog: CatalogModel
    public var helper: any PrivilegedHelper { daemon.helper }
    let appVersion: String

    public var step: Step = .welcome
    public private(set) var checking = false
    public private(set) var fixing: String?
    public private(set) var fixError: String?
    public var selectedKitId: String?
    public var region: Schemas.Region?
    public var kitVolumeId: String?
    public private(set) var plan: PlanModel?

    public init(
        store: HarborStore,
        daemon: DaemonController,
        catalog: CatalogModel,
        appVersion: String = "0"
    ) {
        self.store = store
        self.daemon = daemon
        self.catalog = catalog
        self.appVersion = appVersion
    }

    // MARK: Navigation

    public var canContinue: Bool {
        switch step {
        case .welcome: true
        case .daemon: daemon.status == .enabled && store.connection == .connected
        case .drives: store.volumes.contains { $0.adopted && $0.primary }
        case .checklist: !checking
        case .kit: selectedKit != nil && (!kitNeedsRegion || region != nil)
        case .plan: plan?.phase == .applied
        case .done: false
        }
    }

    public func next() async {
        guard canContinue, let next = Step(rawValue: step.rawValue + 1) else { return }
        step = next
        await enter(next)
    }

    public func back() {
        guard let previous = Step(rawValue: step.rawValue - 1), step != .done else { return }
        step = previous
    }

    private func enter(_ step: Step) async {
        switch step {
        case .daemon:
            daemon.refresh()
        case .checklist:
            if serverRun == nil { await runChecks() }
        case .kit:
            await catalog.load()
            if kitVolumeId == nil { kitVolumeId = store.volumes.first { $0.primary }?.id }
        case .plan:
            await makePlan()
        case .done:
            await store.completeSetup()
        case .welcome, .drives:
            break
        }
    }

    /// Finishes without a starter kit; items can be added from the catalog later.
    public func skipKit() async {
        step = .done
        await store.completeSetup()
    }

    // MARK: Daemon

    public func installDaemon() async {
        await daemon.install(appVersion: appVersion)
        if daemon.status == .enabled { await store.refresh() }
    }

    /// Waits for the user to approve Snug Harbor in Login Items, then finishes installing.
    public func finishDaemonInstall() async {
        await daemon.finishAfterApproval(appVersion: appVersion)
        if daemon.status == .enabled { await store.refresh() }
    }

    // MARK: Checklist

    /// The newest finished run that has server checks.
    public var serverRun: Schemas.ReadinessRun? {
        [store.readiness?.quick, store.readiness?.full]
            .compactMap { $0 }
            .filter { run in run.checks.contains { $0.group == .server } }
            .max { $0.startedAt < $1.startedAt }
    }

    public var checklist: [ChecklistItem] {
        var items = (serverRun?.checks ?? []).filter { $0.group == .server }.map(Self.item)
        if let index = items.firstIndex(where: { $0.id == "background_item" }) {
            items[index] = backgroundItem(from: items[index])
        } else {
            items.append(backgroundItem(from: nil))
        }
        items.append(homeNetworkItem)
        return items
    }

    public var checklistNeedsAttention: Int {
        checklist.filter { $0.result != .pass }.count
    }

    static func item(_ check: Schemas.ReadinessCheck) -> ChecklistItem {
        let result: ChecklistItem.Result = switch check.result {
        case .pass: .pass
        case .warn: .warn
        case .fail: .fail
        case .skipped: .unknown
        }
        var fix: ChecklistItem.Fix?
        if result != .pass {
            if check.fixAction == .backgroundItem {
                fix = .backgroundItem
            } else if check.fixAction == .confirmFixedAddress {
                fix = .confirmFixedAddress(instructions: check.fix)
            } else if let action = check.fixAction {
                fix = .automatic(action, command: check.fix)
            } else if let command = check.fix {
                fix = .manual(command: command)
            }
        }
        return ChecklistItem(id: check.id, title: check.title, detail: check.message, result: result, fix: fix)
    }

    /// harbord can't see whether the user approved it, so the app's own view of the background item wins.
    private func backgroundItem(from server: ChecklistItem?) -> ChecklistItem {
        let title = server?.title ?? "Background item allowed"
        switch daemon.status {
        case .enabled:
            return ChecklistItem(id: "background_item", title: title, detail: "harbord starts at boot, before anyone logs in.", result: .pass)
        case .requiresApproval:
            return ChecklistItem(id: "background_item", title: title, detail: "Allow Snug Harbor in System Settings › General › Login Items & Extensions.", result: .fail, fix: .backgroundItem)
        case .notRegistered, .notFound:
            if let problem = daemon.bundleProblem {
                return ChecklistItem(id: "background_item", title: title, detail: problem.message, result: .fail)
            }
            return ChecklistItem(id: "background_item", title: title, detail: "harbord isn't registered to start at boot.", result: .fail, fix: .backgroundItem)
        }
    }

    /// Automatic sharing only happens on a network marked as home; harbord identifies the network.
    var homeNetworkItem: ChecklistItem {
        let title = "Home network"
        guard let network = store.lan?.network?.value1 else {
            return ChecklistItem(id: "home_network", title: title,
                                 detail: "Snug Harbor can't identify this network yet, so sharing won't turn on by itself. You can still turn it on by hand.",
                                 result: .unknown)
        }
        if network.home {
            return ChecklistItem(id: "home_network", title: title,
                                 detail: "Sharing turns on by itself here when the internet goes down.", result: .pass)
        }
        return ChecklistItem(id: "home_network", title: title,
                             detail: "Sharing only turns on by itself on networks you mark as home. Mark this one if this Mac lives here (router \(network.routerIpv4)).",
                             result: .warn, fix: .markHomeNetwork)
    }

    public func runChecks() async {
        checking = true
        defer { checking = false }
        await runReadinessToEnd(.quick)
    }

    /// Starts a readiness run and follows it until it finishes.
    func runReadinessToEnd(_ level: Schemas.ReadinessLevel) async {
        await store.runReadiness(level)
        guard var run = store.readiness?.running else { return }
        let deadline = Date().addingTimeInterval(120)
        while run.finishedAt == nil, Date() < deadline, !Task.isCancelled {
            try? await Task.sleep(for: .milliseconds(500))
            guard let latest = try? await APIError.unwrap(
                store.api.getReadinessRun(path: .init(runId: run.id)), { try $0.ok.body.json }
            ) else { continue }
            run = latest
            store.applyReadiness(latest)
        }
    }

    public func applyFix(_ item: ChecklistItem) async {
        guard let fix = item.fix else { return }
        fixError = nil
        fixing = item.id
        defer { fixing = nil }
        switch fix {
        case .automatic(let action, _):
            do {
                try await helper.apply(action)
                await runReadinessToEnd(.quick)
            } catch {
                fixError = HarborStore.describe(error)
            }
        case .backgroundItem:
            if daemon.status == .requiresApproval {
                daemon.openLoginItemsSettings()
            } else {
                await installDaemon()
            }
        case .confirmFixedAddress:
            if await store.updateLanSettings(.init(fixedAddressConfirmed: true)) {
                await runReadinessToEnd(.quick)
            } else {
                fixError = store.lastError
            }
        case .markHomeNetwork:
            await store.setHomeNetwork(true)
            if store.lan?.network?.value1.home != true { fixError = store.lastError }
        case .manual:
            break
        }
    }

    // MARK: Kit and plan

    public var selectedKit: Schemas.Kit? {
        catalog.kits.first { $0.id == selectedKitId }
    }

    public var kitNeedsRegion: Bool {
        selectedKit.map(CatalogModel.kitNeedsRegion) ?? false
    }

    /// Kits whose drive size fits the target drive's free space, smallest first.
    public var recommendedKitId: String? {
        let free = store.volume(id: kitVolumeId)?.freeBytes ?? store.volumes.first { $0.primary }?.freeBytes ?? 0
        return catalog.kits.filter { $0.driveBytes <= free }.max { $0.driveBytes < $1.driveBytes }?.id
    }

    public func makePlan() async {
        guard let kit = selectedKit else { return }
        let model = plan ?? PlanModel(store: store)
        plan = model
        await model.create(CatalogModel.kitRequest(kit, region: region, volumeId: kitVolumeId))
    }

    public func applyPlan() async {
        guard let plan, await plan.apply() else { return }
        await next()
    }
}
