import Foundation
import Observation
import os
import RestockAPI
import RestockHelperShared
import ServiceManagement

public enum DaemonStatus: Equatable, Sendable {
    case notRegistered
    case enabled
    /// Registered, but the user still has to allow it in Login Items & Extensions.
    case requiresApproval
    /// macOS has no record of the daemon. Recent macOS reports this for a bundled daemon that was never registered, so it
    /// doesn't mean the files are missing; `DaemonBundle` checks that.
    case notFound

    /// Not registered yet, so `register()` is the way forward.
    public var needsRegistering: Bool { self == .notRegistered || self == .notFound }
}

/// Why this copy of the app can't install its daemons.
public enum DaemonBundleProblem: Equatable, Sendable {
    /// Running from a mounted disk image or a translocated copy, which would leave the daemons pointing at a path that
    /// goes away.
    case notInApplications(path: String)
    /// Files the daemons need aren't in the bundle.
    case missingFiles([String])

    public var message: String {
        switch self {
        case .notInApplications:
            "Restock is running from the disk image or a temporary copy, so it can't install restockd. Move Restock to Applications and open it from there."
        case .missingFiles(let files):
            "This copy of Restock is missing \(files.joined(separator: ", ")). Reinstall Restock from the disk image."
        }
    }
}

/// The files in an app bundle that the two LaunchDaemons need.
public struct DaemonBundle: Sendable {
    public static let requiredFiles = [
        "Contents/Library/LaunchDaemons/\(LaunchDaemonService.plistName)",
        "Contents/Library/LaunchDaemons/\(LaunchDaemonService.helperPlistName)",
        "Contents/MacOS/restockd",
        "Contents/MacOS/restock-helper",
    ]

    public let url: URL

    public init(url: URL) {
        self.url = url
    }

    public var problem: DaemonBundleProblem? {
        let path = url.standardizedFileURL.path
        if path.hasPrefix("/Volumes/") || path.contains("/AppTranslocation/") {
            return .notInApplications(path: path)
        }
        let missing = Self.requiredFiles.filter { !FileManager.default.fileExists(atPath: url.appending(path: $0).path) }
        if !missing.isEmpty { return .missingFiles(missing.map { ($0 as NSString).lastPathComponent }) }
        return nil
    }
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
    /// What's under way, such as "Installing…", while an install or uninstall runs.
    public private(set) var progress: String?
    /// Set when this copy of the app can't install the daemons at all.
    public let bundleProblem: DaemonBundleProblem?
    /// Set while restockd is installed but hasn't answered for a while, saying why where launchd can tell.
    public private(set) var stall: DaemonStall?
    @ObservationIgnored private let jobProbe: any DaemonJobProbe
    @ObservationIgnored private let defaults: UserDefaults
    static let registeredVersionKey = "daemon.registeredVersion"
    static let logger = Logger(subsystem: "io.github.atiannicelli.restock", category: "daemon")

    public init(
        service: any DaemonService,
        helperService: any DaemonService,
        helper: any PrivilegedHelper,
        bundleProblem: DaemonBundleProblem? = nil,
        jobProbe: any DaemonJobProbe = LaunchctlProbe(),
        defaults: UserDefaults = .standard
    ) {
        self.service = service
        self.helperService = helperService
        self.helper = helper
        self.bundleProblem = bundleProblem
        self.jobProbe = jobProbe
        self.defaults = defaults
        self.status = Self.combine(daemon: service.status, helper: helperService.status)
    }

    static func combine(daemon: DaemonStatus, helper: DaemonStatus) -> DaemonStatus {
        if daemon == .requiresApproval || helper == .requiresApproval { return .requiresApproval }
        if daemon == .enabled, helper == .enabled { return .enabled }
        if daemon == .notFound || helper == .notFound { return .notFound }
        return .notRegistered
    }

    public func refresh() {
        status = Self.combine(daemon: service.status, helper: helperService.status)
    }

    /// Registers restock-helper, has it create `_restock` and restockd's folders, then registers restockd. If macOS wants
    /// the user's approval first, opens Login Items and stops; calling this again after approval carries on.
    public func install(appVersion: String) async {
        error = nil
        if let bundleProblem {
            error = bundleProblem.message
            refresh()
            return
        }
        progress = "Installing…"
        defer { progress = nil }
        Self.log("install from", helper: helperService.status, restockd: service.status)
        do {
            if helperService.status.needsRegistering {
                try Self.register(helperService)
                Self.logger.notice("registered restock-helper: \(String(describing: self.helperService.status), privacy: .public)")
            }
            if helperService.status == .enabled {
                try await helper.prepareService()
                Self.logger.notice("restock-helper prepared restockd's account and folders")
                if service.status != .enabled {
                    try Self.register(service)
                    Self.logger.notice("registered restockd: \(String(describing: self.service.status), privacy: .public)")
                }
                defaults.set(appVersion, forKey: Self.registeredVersionKey)
            }
        } catch {
            self.error = RestockStore.describe(error)
            Self.logger.error("install failed: \(String(describing: error), privacy: .public)")
        }
        refresh()
        if status == .requiresApproval {
            service.openLoginItemsSettings()
        } else if status != .enabled, error == nil {
            let (name, stuck) = helperService.status == .enabled ? ("restockd", service.status) : ("restock-helper", helperService.status)
            error = "macOS didn't register \(name); it still reports it as \(stuck == .notFound ? "not found" : "not registered"). Check System Settings › General › Login Items & Extensions, then try again."
        }
        Self.log("install left", helper: helperService.status, restockd: service.status)
    }

    private static func log(_ what: String, helper: DaemonStatus, restockd: DaemonStatus) {
        logger.notice("\(what, privacy: .public) restock-helper \(String(describing: helper), privacy: .public), restockd \(String(describing: restockd), privacy: .public)")
    }

    /// macOS can report a daemon's first registration as an error while it waits for the user's approval in Login Items.
    /// That's the normal path, not a failure.
    static func register(_ service: any DaemonService) throws {
        do {
            try service.register()
        } catch {
            if service.status != .requiresApproval, service.status != .enabled { throw error }
        }
    }

    /// While macOS waits for the user to approve Restock in Login Items, checks again every `interval` and carries on
    /// with the install once they have. Returns when nothing is waiting for approval any more.
    public func finishAfterApproval(appVersion: String, every interval: Duration = .seconds(2)) async {
        while status == .requiresApproval {
            do { try await Task.sleep(for: interval) } catch { return }
            refresh()
            // The helper was approved; restockd still needs registering, which may ask for approval again.
            if status.needsRegistering, helperService.status == .enabled { await install(appVersion: appVersion) }
        }
    }

    /// Stops and unregisters restockd, then the helper. Stock on the drives and the `_restock` account are left alone.
    public func uninstall() async {
        error = nil
        progress = "Uninstalling…"
        defer { progress = nil }
        do {
            try await service.unregister()
            defaults.removeObject(forKey: Self.registeredVersionKey)
            try await helperService.unregister()
        } catch {
            self.error = error.localizedDescription
            Self.logger.error("uninstall failed: \(String(describing: error), privacy: .public)")
        }
        refresh()
        Self.log("uninstall left", helper: helperService.status, restockd: service.status)
    }

    public func openLoginItemsSettings() {
        service.openLoginItemsSettings()
    }

    /// While restockd is installed but `answering` says it isn't, waits `grace`, then asks launchd why and sets `stall`,
    /// asking again every `interval`. Clears `stall` once restockd answers. Runs until cancelled.
    public func watchForAnswer(grace: Duration = .seconds(30), every interval: Duration = .seconds(5), answering: () -> Bool) async {
        let clock = ContinuousClock()
        var since: ContinuousClock.Instant?
        while !Task.isCancelled {
            if status == .enabled, !answering() {
                let start = since ?? clock.now
                since = start
                if clock.now - start >= grace {
                    let lookup = await jobProbe.lookup()
                    let found = DaemonStall(lookup)
                    // It may have answered during the lookup.
                    if status == .enabled, !answering(), found != stall {
                        Self.logger.error("restockd isn't answering: \(String(describing: found), privacy: .public) from \(String(describing: lookup), privacy: .public)")
                        stall = found
                    }
                }
            }
            if status != .enabled || answering() {
                since = nil
                stall = nil
            }
            do { try await Task.sleep(for: interval) } catch { return }
        }
    }

    /// After an app update, launchd still runs the old restockd until it restarts; ask it to restart so the
    /// bundled binary takes over. Also registers restock-helper for installs made before the app bundled it.
    @discardableResult
    public func reconcile(appVersion: String, store: RestockStore) async -> Bool {
        if service.status == .enabled, helperService.status.needsRegistering, bundleProblem == nil {
            do {
                try Self.register(helperService)
            } catch {
                self.error = error.localizedDescription
            }
        }
        refresh()
        guard service.status == .enabled else { return false }
        let registered = defaults.string(forKey: Self.registeredVersionKey)
        defaults.set(appVersion, forKey: Self.registeredVersionKey)
        guard let registered, registered != appVersion else { return false }
        // A new version may expect different ownership of restockd's folders.
        if helperService.status == .enabled {
            do {
                try await helper.prepareService()
            } catch {
                self.error = error.localizedDescription
            }
        }
        await store.restartDaemon()
        return true
    }
}
