import Foundation
import Observation
import HarborAPI

/// Immich: its status, Apple's container runtime, version approvals and the admin password. The People list is
/// shared with Jellyfin in `MediaModel`.
@MainActor
@Observable
public final class PhotosModel {
    public static let serverItem = "immich"
    /// Immich's machine-learning models, stowed so search and faces work offline.
    public static let modelsItem = "immich-ml-models"

    /// A stow plan that adds Immich, with its photo library on `dockId`, and its machine-learning models.
    public static func addRequest(dockId: String?) -> Schemas.StowPlanRequest {
        .init(changes: [
            .add(.init(op: .add, supplyId: serverItem, dockId: dockId)),
            .add(.init(op: .add, supplyId: modelsItem)),
        ])
    }
    /// Immich listens on its own port, as it can't run under a path.
    public static let port = 2283

    public let store: HarborStore
    @ObservationIgnored let passwords: any PasswordStore

    public private(set) var status: Schemas.PhotosStatus?
    public var lastError: String?
    public private(set) var savedAdminPassword = false
    public private(set) var isBusy = false

    public init(store: HarborStore, passwords: any PasswordStore = KeychainPasswordStore()) {
        self.store = store
        self.passwords = passwords
    }

    var api: any APIProtocol { store.api }

    /// Whether Immich is in the stores.
    public var isStowed: Bool { status?.storeId != nil }

    /// The address for the Mac's browser and the Immich apps, such as `http://harbor.local:2283`.
    public var serverURL: String? { status?.serverUrls.first }

    /// The address the QR code carries: an IP address works on every device, the Bonjour name only on some.
    public var qrURL: String? {
        guard let urls = status?.serverUrls else { return nil }
        return urls.first { ShareAddresses.isIPAddressURL($0) } ?? urls.first
    }

    public var webURL: URL? { serverURL.flatMap { URL(string: $0 + "/") } }

    /// Whether the runtime waits for the admin to log in before it can start (FileVault, or no background session).
    public var waitingForLogin: Bool { status?.runtime == .waitingForLogin }

    /// What the app should do about Apple's container runtime, if anything.
    public enum RuntimeAction: Equatable, Sendable {
        /// The runtime isn't installed and the stowed package can be.
        case install(version: String)
        /// The stowed package is a different version from the one installed.
        case update(from: String, to: String)
        /// The runtime is missing and its package isn't stowed yet.
        case waitForStore
    }

    public var runtimeAction: RuntimeAction? {
        guard let status, isStowed else { return nil }
        let stowed = status.runtimePackage != nil ? status.runtimeVersion : nil
        switch (status.runtimeInstalled, stowed) {
        case (nil, nil): return .waitForStore
        case (nil, let to?): return .install(version: to)
        case (let from?, let to?) where from != to: return .update(from: from, to: to)
        default: return nil
        }
    }

    public func load() async {
        do {
            status = try await APIError.unwrap(api.getPhotos()) { try $0.ok.body.json }
        } catch {
            lastError = HarborStore.describe(error)
        }
    }

    /// Refreshes every few seconds until the task is cancelled, for a visible settings tab.
    public func follow(every interval: Duration = .seconds(5)) async {
        while !Task.isCancelled {
            await load()
            try? await Task.sleep(for: interval)
        }
    }

    @discardableResult
    func perform(_ action: () async throws -> Void) async -> Bool {
        isBusy = true
        defer { isBusy = false }
        do {
            try await action()
            lastError = nil
            return true
        } catch {
            lastError = HarborStore.describe(error)
            return false
        }
    }

    /// Has harbor-helper install the stowed runtime package. An update stops Immich and the runtime first, as
    /// Apple's installer won't replace a running runtime, and starts them again afterwards.
    public func installRuntime() async {
        guard let action = runtimeAction, let package = status?.runtimePackage else { return }
        await perform {
            if case .update = action {
                _ = try await APIError.unwrap(api.stopService(path: .init(serviceId: .immich))) { try $0.accepted }
                try await waitForRuntime { $0 != .running && $0 != .starting && $0 != .stopping && $0 != .unhealthy }
            }
            try await store.helper.installContainerRuntime(package: package)
            if case .update = action {
                _ = try await APIError.unwrap(api.startService(path: .init(serviceId: .immich))) { try $0.accepted }
            }
        }
        await load()
    }

    private func waitForRuntime(timeout: Duration = .seconds(120), until done: (Schemas.PhotosStatus.RuntimePayload) -> Bool) async throws {
        let deadline = ContinuousClock.now + timeout
        while ContinuousClock.now < deadline {
            let status = try await APIError.unwrap(api.getPhotos()) { try $0.ok.body.json }
            self.status = status
            if done(status.runtime) { return }
            try await Task.sleep(for: .seconds(1))
        }
        throw PrivilegedHelperError.failed("Immich didn't stop within two minutes, so Snug Harbor didn't update the container runtime.")
    }

    /// Lets Snug Harbor switch Immich to `version`: a major upgrade waiting for approval, or a version it rolled back from.
    public func approve(_ version: String) async {
        await perform {
            status = try await APIError.unwrap(api.approvePhotosUpgrade(body: .json(.init(version: version)))) {
                try $0.ok.body.json
            }
        }
    }

    /// Goes back to the Immich version and database from before the last version switch.
    public func rollBack() async {
        await perform {
            status = try await APIError.unwrap(api.rollBackPhotos()) { try $0.ok.body.json }
        }
    }

    /// Saves the password of Immich's administrator account to the login keychain.
    public func saveAdminPassword() async {
        let saved = await perform {
            let admin = try await APIError.unwrap(api.getPhotosAdmin()) { try $0.ok.body.json }
            guard let url = webURL ?? URL(string: "http://harbor.local:\(Self.port)/") else { return }
            try passwords.save(password: admin.password, account: admin.username, url: url, label: "Immich")
        }
        savedAdminPassword = saved
    }
}
