import Foundation
import Observation
import RestockAPI
import ServiceManagement

public enum DaemonStatus: Equatable, Sendable {
    case notRegistered
    case enabled
    /// Registered, but the user still has to allow it in Login Items & Extensions.
    case requiresApproval
    /// The app bundle doesn't contain the daemon plist (for example a `swift run` build).
    case notFound
}

/// Registers the bundled restockd LaunchDaemon.
public protocol DaemonService: Sendable {
    var status: DaemonStatus { get }
    func register() throws
    func unregister() async throws
    func openLoginItemsSettings()
}

/// The real daemon, from `Contents/Library/LaunchDaemons/` in the app bundle.
public struct LaunchDaemonService: DaemonService {
    public static let plistName = "io.github.atiannicelli.restock.daemon.plist"

    public init() {}

    private var service: SMAppService { SMAppService.daemon(plistName: Self.plistName) }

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
    public private(set) var openedSettings = false
    /// What `register()` leaves the status as.
    public var statusAfterRegister: DaemonStatus = .enabled

    public init(status: DaemonStatus = .enabled) {
        _status = status
    }

    public var status: DaemonStatus { lock.withLock { _status } }

    public func register() throws {
        lock.withLock { _status = statusAfterRegister }
    }

    public func unregister() async throws {
        lock.withLock { _status = .notRegistered }
    }

    public func openLoginItemsSettings() {
        lock.withLock { openedSettings = true }
    }
}

@MainActor
@Observable
public final class DaemonController {
    public let service: any DaemonService
    public private(set) var status: DaemonStatus
    public private(set) var error: String?
    @ObservationIgnored private let defaults: UserDefaults
    static let registeredVersionKey = "daemon.registeredVersion"

    public init(service: any DaemonService, defaults: UserDefaults = .standard) {
        self.service = service
        self.defaults = defaults
        self.status = service.status
    }

    public func refresh() {
        status = service.status
    }

    /// Registers restockd, then sends the user to System Settings if macOS wants approval.
    public func install(appVersion: String) {
        error = nil
        do {
            try service.register()
            defaults.set(appVersion, forKey: Self.registeredVersionKey)
        } catch {
            self.error = error.localizedDescription
        }
        refresh()
        if status == .requiresApproval { service.openLoginItemsSettings() }
    }

    /// Stops and unregisters restockd. Stock on the drives is left alone.
    public func uninstall() async {
        error = nil
        do {
            try await service.unregister()
            defaults.removeObject(forKey: Self.registeredVersionKey)
        } catch {
            self.error = error.localizedDescription
        }
        refresh()
    }

    public func openLoginItemsSettings() {
        service.openLoginItemsSettings()
    }

    /// After an app update, launchd still runs the old restockd until it restarts; ask it to restart so the
    /// bundled binary takes over.
    @discardableResult
    public func reconcile(appVersion: String, store: RestockStore) async -> Bool {
        refresh()
        guard status == .enabled else { return false }
        let registered = defaults.string(forKey: Self.registeredVersionKey)
        defaults.set(appVersion, forKey: Self.registeredVersionKey)
        guard let registered, registered != appVersion else { return false }
        await store.restartDaemon()
        return true
    }
}

/// Applies the server checklist fixes that need root. The real one is `restock-helper` over XPC.
public protocol PrivilegedHelper: Sendable {
    func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws
}

public struct HelperUnavailableError: LocalizedError, Sendable {
    public var errorDescription: String? {
        "Restock can't change this setting for you yet. Run the command shown in Terminal, then check again."
    }
}

/// Used until `restock-helper` ships: every fix falls back to the command the check shows.
public struct UnavailablePrivilegedHelper: PrivilegedHelper {
    public init() {}

    public func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws {
        throw HelperUnavailableError()
    }
}
