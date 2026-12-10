import Foundation
import Observation
import RestockAPI
import RestockKit

/// Checks for app updates. The app wires this to Sparkle; previews and snapshots use a no-op.
@MainActor
public protocol AppUpdater: AnyObject {
    var canCheckForUpdates: Bool { get }
    var automaticallyChecksForUpdates: Bool { get set }
    func checkForUpdates()
}

@MainActor
public final class NoUpdater: AppUpdater {
    public init() {}
    public var canCheckForUpdates: Bool { false }
    public var automaticallyChecksForUpdates = false
    public func checkForUpdates() {}
}

public enum Screen: String, CaseIterable, Identifiable, Hashable, Sendable {
    case status, catalog, stock, storage, sharing, readiness

    public var id: String { rawValue }

    public var title: String {
        switch self {
        case .status: "Status"
        case .catalog: "Catalog"
        case .stock: "Stock"
        case .storage: "Storage"
        case .sharing: "Sharing"
        case .readiness: "Offline readiness"
        }
    }

    public var symbol: String {
        switch self {
        case .status: "gauge.with.dots.needle.67percent"
        case .catalog: "square.grid.2x2"
        case .stock: "shippingbox"
        case .storage: "externaldrive"
        case .sharing: "wifi.router"
        case .readiness: "checkmark.shield"
        }
    }
}

/// Everything the scenes share.
@MainActor
@Observable
public final class AppEnvironment {
    public let store: RestockStore
    public let catalog: CatalogModel
    public let daemon: DaemonController
    public let onboarding: OnboardingModel
    public let media: MediaModel
    public let photos: PhotosModel
    public let updater: any AppUpdater
    public let appVersion: String

    public var screen: Screen = .status
    /// The storage plan sheet; set it to show a plan before anything is stocked.
    public var plan: PlanModel?
    public var showOnboarding = false
    /// Opens the Settings window. The app sets it; previews and snapshots leave it a no-op.
    @ObservationIgnored public var openSettings: () -> Void = {}
    @ObservationIgnored private var daemonWatch: Task<Void, Never>?

    public init(
        api: any APIProtocol,
        daemonService: any DaemonService,
        helperService: any DaemonService,
        helper: any PrivilegedHelper,
        updater: any AppUpdater = NoUpdater(),
        passwords: any PasswordStore = KeychainPasswordStore(),
        bundleProblem: DaemonBundleProblem? = nil,
        jobProbe: any DaemonJobProbe = LaunchctlProbe(),
        defaults: UserDefaults = .standard,
        appVersion: String = Bundle.main.object(forInfoDictionaryKey: "CFBundleVersion") as? String ?? "0"
    ) {
        let store = RestockStore(api: api, helper: helper)
        let catalog = CatalogModel(store: store)
        let daemon = DaemonController(
            service: daemonService, helperService: helperService, helper: helper, bundleProblem: bundleProblem,
            jobProbe: jobProbe, defaults: defaults)
        self.store = store
        self.catalog = catalog
        self.daemon = daemon
        self.media = MediaModel(store: store, passwords: passwords)
        self.photos = PhotosModel(store: store, passwords: passwords)
        self.updater = updater
        self.appVersion = appVersion
        self.onboarding = OnboardingModel(
            store: store, daemon: daemon, catalog: catalog, appVersion: appVersion
        )
    }

    /// Opens the storage plan sheet for `request`.
    public func review(_ request: Schemas.PlanRequest) {
        let model = PlanModel(store: store)
        plan = model
        Task { await model.create(request) }
    }

    public func closePlan() {
        guard let plan else { return }
        self.plan = nil
        if plan.phase != .applied {
            Task { await plan.discard() }
        } else {
            catalog.clearPicks()
        }
    }

    /// Starts following restockd, restarting it first if the app was updated.
    public func start() async {
        store.start()
        if daemonWatch == nil {
            daemonWatch = Task { [daemon, store] in await daemon.watchForAnswer { store.connection == .connected } }
        }
        await store.refresh()
        await daemon.reconcile(appVersion: appVersion, store: store)
        if store.needsSetup || daemon.status != .enabled {
            showOnboarding = true
        } else if await store.needsSetupOnceConnected() {
            showOnboarding = true
        }
    }
}
