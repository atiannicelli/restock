import Foundation
import Observation
import RestockAPI

/// First run: install restockd, choose drives, get the Mac ready to run unattended, pick a starter kit, and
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
            /// restock-helper can apply it; `command` is the manual fallback.
            case automatic(Schemas.ReadinessCheck.FixActionPayload, command: String?)
            /// Register the daemon or open Login Items & Extensions.
            case backgroundItem
            /// Only the user can do it, for example a DHCP reservation on the router.
            case confirm
            case manual(command: String)
        }

        public var id: String
        public var title: String
        public var detail: String?
        public var result: Result
        public var fix: Fix?
    }

    public let store: RestockStore
    public let daemon: DaemonController
    public let catalog: CatalogModel
    public var helper: any PrivilegedHelper { daemon.helper }
    @ObservationIgnored private let defaults: UserDefaults
    let appVersion: String

    public var step: Step = .welcome
    public private(set) var checking = false
    public private(set) var fixing: String?
    public private(set) var fixError: String?
    public var selectedKitId: String?
    public var region: Schemas.Region?
    public var kitVolumeId: String?
    public private(set) var plan: PlanModel?

    static let fixedAddressKey = "onboarding.fixedAddressConfirmed"

    public init(
        store: RestockStore,
        daemon: DaemonController,
        catalog: CatalogModel,
        defaults: UserDefaults = .standard,
        appVersion: String = "0"
    ) {
        self.store = store
        self.daemon = daemon
        self.catalog = catalog
        self.defaults = defaults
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

    /// Waits for the user to approve Restock in Login Items, then finishes installing.
    public func finishDaemonInstall() async {
        await daemon.finishAfterApproval(appVersion: appVersion)
        if daemon.status == .enabled { await store.refresh() }
    }

    // MARK: Checklist

    public var fixedAddressConfirmed: Bool {
        get { defaults.bool(forKey: Self.fixedAddressKey) }
        set { withMutation(keyPath: \.fixedAddressConfirmed) { defaults.set(newValue, forKey: Self.fixedAddressKey) } }
    }

    /// The newest finished run that has server checks.
    public var serverRun: Schemas.ReadinessRun? {
        [store.readiness?.quick, store.readiness?.full]
            .compactMap { $0 }
            .filter { run in run.checks.contains { $0.group == .server } }
            .max { $0.startedAt < $1.startedAt }
    }

    public var checklist: [ChecklistItem] {
        access(keyPath: \.fixedAddressConfirmed)
        var items = (serverRun?.checks ?? []).filter { $0.group == .server }.map(Self.item)
        if let index = items.firstIndex(where: { $0.id == "background_item" }) {
            items[index] = backgroundItem(from: items[index])
        } else {
            items.append(backgroundItem(from: nil))
        }
        let routerAddress = store.connectivity?.router.address
        let ip = store.lan?.interfaces.compactMap(\.ipv4).first
        items.append(ChecklistItem(
            id: "fixed_address",
            title: "Fixed network address",
            detail: fixedAddressConfirmed
                ? "You reserved \(ip ?? "this Mac's address") on the router."
                : "Reserve \(ip.map { "\($0) for this Mac" } ?? "this Mac's address") in your router's DHCP settings\(routerAddress.map { " (\($0))" } ?? ""), so other devices can always find it.",
            result: fixedAddressConfirmed ? .pass : .warn,
            fix: fixedAddressConfirmed ? nil : .confirm
        ))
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
            } else if let action = check.fixAction {
                fix = .automatic(action, command: check.fix)
            } else if let command = check.fix {
                fix = .manual(command: command)
            }
        }
        return ChecklistItem(id: check.id, title: check.title, detail: check.message, result: result, fix: fix)
    }

    /// restockd can't see whether the user approved it, so the app's own view of the background item wins.
    private func backgroundItem(from server: ChecklistItem?) -> ChecklistItem {
        let title = server?.title ?? "Background item allowed"
        switch daemon.status {
        case .enabled:
            return ChecklistItem(id: "background_item", title: title, detail: "restockd starts at boot, before anyone logs in.", result: .pass)
        case .requiresApproval:
            return ChecklistItem(id: "background_item", title: title, detail: "Allow Restock in System Settings › General › Login Items & Extensions.", result: .fail, fix: .backgroundItem)
        case .notRegistered, .notFound:
            return ChecklistItem(id: "background_item", title: title, detail: "restockd isn't registered to start at boot.", result: .fail, fix: .backgroundItem)
        }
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
                fixError = RestockStore.describe(error)
            }
        case .backgroundItem:
            if daemon.status == .requiresApproval {
                daemon.openLoginItemsSettings()
            } else {
                await installDaemon()
            }
        case .confirm:
            fixedAddressConfirmed = true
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
