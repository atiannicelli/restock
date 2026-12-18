import Foundation
import Observation
import HarborAPI
import HarborKit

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
    case status, manifest, stores, storage, sharing, seaworthy

    public var id: String { rawValue }

    public var title: String {
        switch self {
        case .status: "Status"
        case .manifest: "Manifest"
        case .stores: "Stores"
        case .storage: "Storage"
        case .sharing: "Sharing"
        case .seaworthy: "Seaworthy check"
        }
    }

    public var symbol: String {
        switch self {
        case .status: "gauge.with.dots.needle.67percent"
        case .manifest: "square.grid.2x2"
        case .stores: "shippingbox"
        case .storage: "externaldrive"
        case .sharing: "wifi.router"
        case .seaworthy: "checkmark.shield"
        }
    }
}

/// The tabs of the Settings window.
public enum SettingsTab: String, Hashable, Sendable {
    case general, manifest, media, photos, updates, about
}

/// Everything the scenes share.
@MainActor
@Observable
public final class AppEnvironment {
    public let store: HarborStore
    public let manifest: ManifestModel
    public let daemon: DaemonController
    public let onboarding: OnboardingModel
    public let media: MediaModel
    public let photos: PhotosModel
    public let seaworthyFixes: SeaworthyFixModel
    public let updater: any AppUpdater
    public let appVersion: String

    public var screen: Screen = .status
    /// The tab the Settings window shows.
    public var settingsTab: SettingsTab = .general
    /// The stow plan sheet; set it to show a stow plan before anything is stowed.
    public var stowPlan: StowPlanModel?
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
        let store = HarborStore(api: api, helper: helper)
        let manifest = ManifestModel(store: store)
        let daemon = DaemonController(
            service: daemonService, helperService: helperService, helper: helper, bundleProblem: bundleProblem,
            jobProbe: jobProbe, defaults: defaults)
        self.store = store
        self.manifest = manifest
        self.daemon = daemon
        self.media = MediaModel(store: store, passwords: passwords)
        self.photos = PhotosModel(store: store, passwords: passwords)
        self.seaworthyFixes = SeaworthyFixModel(store: store, daemon: daemon, appVersion: appVersion)
        self.updater = updater
        self.appVersion = appVersion
        self.onboarding = OnboardingModel(
            store: store, daemon: daemon, manifest: manifest, appVersion: appVersion
        )
    }

    /// Takes the user to where a seaworthy check's steps are done: a screen of the main window, or a Settings tab.
    public func open(_ destination: SeaworthyDestination) {
        switch destination {
        case .services: screen = .status
        case .stores: screen = .stores
        case .storage: screen = .storage
        case .sharing: screen = .sharing
        case .mediaSettings:
            settingsTab = .media
            openSettings()
        case .photosSettings:
            settingsTab = .photos
            openSettings()
        }
    }

    /// Opens the stow plan sheet for `request`.
    public func review(_ request: Schemas.StowPlanRequest) {
        let model = StowPlanModel(store: store)
        stowPlan = model
        Task { await model.create(request) }
    }

    public func closeStowPlan() {
        guard let stowPlan else { return }
        self.stowPlan = nil
        if stowPlan.phase != .applied {
            Task { await stowPlan.discard() }
        } else {
            manifest.clearPicks()
        }
    }

    /// Starts following harbord, restarting it first if the app was updated.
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
