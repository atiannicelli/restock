import Foundation
import Observation
import RestockAPI
import RestockHelperShared
import ServiceManagement

public enum DaemonStatus: Equatable, Sendable {
    case notRegistered
    case enabled
    /// Registered, but the user still has to allow it in Login Items & Extensions.
    case requiresApproval
    /// The app bundle doesn't contain the daemon plist (for example a `swift run` build).
    case notFound
}

/// Registers one of the bundled LaunchDaemons.
public protocol DaemonService: Sendable {
    var status: DaemonStatus { get }
    func register() throws
    func unregister() async throws
    func openLoginItemsSettings()
}

/// A LaunchDaemon from `Contents/Library/LaunchDaemons/` in the app bundle.
public struct LaunchDaemonService: DaemonService {
    public static let plistName = "io.github.atiannicelli.restock.daemon.plist"
    public static let helperPlistName = HelperIdentity.plistName

    public let plistName: String

    /// restockd by default; pass `helperPlistName` for restock-helper.
    public init(plistName: String = LaunchDaemonService.plistName) {
        self.plistName = plistName
    }

    private var service: SMAppService { SMAppService.daemon(plistName: plistName) }

    public var status: DaemonStatus {
        switch service.status {
        case .notRegistered: .notRegistered
        case .enabled: .enabled
        case .requiresApproval: .requiresApproval
        case .notFound: .notFound
        @unknown default: .notFound
        }
    }

    public func register() throws {
        try service.register()
    }

    public func unregister() async throws {
        try await service.unregister()
    }

    public func openLoginItemsSettings() {
        SMAppService.openSystemSettingsLoginItems()
    }
}

/// A stand-in for development against the mock and for tests.
public final class FakeDaemonService: DaemonService, @unchecked Sendable {
    private let lock = NSLock()
    private var _status: DaemonStatus
    private var _openedSettings = false
    private var _registerCount = 0
    /// What `register()` leaves the status as.
    public var statusAfterRegister: DaemonStatus = .enabled
    /// `register()` throws after setting the status, as macOS does while it waits for approval.
    public var registerThrows = false

    public init(status: DaemonStatus = .enabled) {
        _status = status
    }

    public var status: DaemonStatus {
        get { lock.withLock { _status } }
        set { lock.withLock { _status = newValue } }
    }
    public var openedSettings: Bool { lock.withLock { _openedSettings } }
    public var registerCount: Int { lock.withLock { _registerCount } }

    public func register() throws {
        lock.withLock {
            _registerCount += 1
            _status = statusAfterRegister
        }
        if registerThrows { throw CocoaError(.featureUnsupported) }
    }

    public func unregister() async throws {
        lock.withLock { _status = .notRegistered }
    }

    public func openLoginItemsSettings() {
        lock.withLock { _openedSettings = true }
    }
}

/// Installs and tracks the two LaunchDaemons: restock-helper, which creates the `_restock` account restockd runs as, and
/// restockd itself.
@MainActor
@Observable
public final class DaemonController {
    public let service: any DaemonService
    public let helperService: any DaemonService
    public let helper: any PrivilegedHelper
    /// Both daemons together: enabled only when both are.
    public private(set) var status: DaemonStatus
    public private(set) var error: String?
    @ObservationIgnored private let defaults: UserDefaults
    static let registeredVersionKey = "daemon.registeredVersion"

    public init(
        service: any DaemonService,
        helperService: any DaemonService,
        helper: any PrivilegedHelper,
        defaults: UserDefaults = .standard
    ) {
        self.service = service
        self.helperService = helperService
        self.helper = helper
        self.defaults = defaults
        self.status = Self.combine(daemon: service.status, helper: helperService.status)
    }

    static func combine(daemon: DaemonStatus, helper: DaemonStatus) -> DaemonStatus {
        if daemon == .notFound || helper == .notFound { return .notFound }
        if daemon == .requiresApproval || helper == .requiresApproval { return .requiresApproval }
        if daemon == .enabled, helper == .enabled { return .enabled }
        return .notRegistered
    }

    public func refresh() {
        status = Self.combine(daemon: service.status, helper: helperService.status)
    }

    /// Registers restock-helper, has it create `_restock` and restockd's folders, then registers restockd. If macOS wants
    /// the user's approval first, opens Login Items and stops; calling this again after approval carries on.
    public func install(appVersion: String) async {
        error = nil
        do {
            if helperService.status == .notRegistered { try Self.register(helperService) }
            if helperService.status == .enabled {
                try await helper.prepareService()
                if service.status != .enabled { try Self.register(service) }
                defaults.set(appVersion, forKey: Self.registeredVersionKey)
            }
        } catch {
            self.error = RestockStore.describe(error)
        }
        refresh()
        if status == .requiresApproval { service.openLoginItemsSettings() }
    }

    /// macOS can report a daemon's first registration as an error while it waits for the user's approval in Login Items.
    /// That's the normal path, not a failure.
    static func register(_ service: any DaemonService) throws {
        do {
            try service.register()
        } catch {
            if service.status != .requiresApproval { throw error }
        }
    }

    /// While macOS waits for the user to approve Restock in Login Items, checks again every `interval` and carries on
    /// with the install once they have. Returns when nothing is waiting for approval any more.
    public func finishAfterApproval(appVersion: String, every interval: Duration = .seconds(2)) async {
        while status == .requiresApproval {
            do { try await Task.sleep(for: interval) } catch { return }
            refresh()
            // The helper was approved; restockd still needs registering, which may ask for approval again.
            if status == .notRegistered, helperService.status == .enabled { await install(appVersion: appVersion) }
        }
    }

    /// Stops and unregisters restockd, then the helper. Stock on the drives and the `_restock` account are left alone.
    public func uninstall() async {
        error = nil
        do {
            try await service.unregister()
            defaults.removeObject(forKey: Self.registeredVersionKey)
            try await helperService.unregister()
        } catch {
            self.error = error.localizedDescription
        }
        refresh()
    }

    public func openLoginItemsSettings() {
        service.openLoginItemsSettings()
    }

    /// After an app update, launchd still runs the old restockd until it restarts; ask it to restart so the
    /// bundled binary takes over. Also registers restock-helper for installs made before the app bundled it.
    @discardableResult
    public func reconcile(appVersion: String, store: RestockStore) async -> Bool {
        if service.status == .enabled, helperService.status == .notRegistered {
            do {
                try helperService.register()
            } catch {
                self.error = error.localizedDescription
            }
        }
        refresh()
        guard service.status == .enabled else { return false }
        let registered = defaults.string(forKey: Self.registeredVersionKey)
        defaults.set(appVersion, forKey: Self.registeredVersionKey)
        guard let registered, registered != appVersion else { return false }
        await store.restartDaemon()
        return true
    }
}
