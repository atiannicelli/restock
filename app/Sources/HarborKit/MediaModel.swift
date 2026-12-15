import Foundation
import Observation
import HarborAPI
import Security

/// Saves a password where the user can find it again.
public protocol PasswordStore: Sendable {
    /// Saves `password` for `account` at `url`, replacing an earlier one. `label` names the app in Keychain Access.
    func save(password: String, account: String, url: URL, label: String) throws
}

/// The user's login keychain, as an internet password Keychain Access and browsers can find.
public struct KeychainPasswordStore: PasswordStore {
    public struct Failure: Error, LocalizedError {
        public var status: OSStatus
        public var errorDescription: String? {
            let message = SecCopyErrorMessageString(status, nil) as String? ?? "error \(status)"
            return "Snug Harbor couldn't save the password to the keychain: \(message)"
        }
    }

    public init() {}

    public func save(password: String, account: String, url: URL, label: String) throws {
        guard let host = url.host() else { throw Failure(status: errSecParam) }
        var query: [String: Any] = [
            kSecClass as String: kSecClassInternetPassword,
            kSecAttrServer as String: host,
            kSecAttrProtocol as String: url.scheme == "https" ? kSecAttrProtocolHTTPS : kSecAttrProtocolHTTP,
            kSecAttrAccount as String: account,
        ]
        if let port = url.port { query[kSecAttrPort as String] = port }
        if !url.path().isEmpty { query[kSecAttrPath as String] = url.path() }
        let data = Data(password.utf8)
        let updated = SecItemUpdate(query as CFDictionary, [kSecValueData as String: data] as CFDictionary)
        if updated == errSecSuccess { return }
        guard updated == errSecItemNotFound else { throw Failure(status: updated) }
        query[kSecValueData as String] = data
        query[kSecAttrLabel as String] = "\(host) (\(label))"
        let added = SecItemAdd(query as CFDictionary, nil)
        guard added == errSecSuccess else { throw Failure(status: added) }
    }
}

/// Jellyfin: its status, its drive, the People who have accounts, and version approvals.
@MainActor
@Observable
public final class MediaModel {
    public static let serverItem = "jellyfin"

    public let store: HarborStore
    @ObservationIgnored let passwords: any PasswordStore

    public private(set) var status: Schemas.MediaStatus?
    public private(set) var people: [Schemas.Person] = []
    /// A new password to show once, after adding someone or resetting their password.
    public var credentials: Schemas.PersonCredentials?
    public var lastError: String?
    /// Set briefly after the admin password is saved.
    public private(set) var savedAdminPassword = false
    public private(set) var isBusy = false

    public init(store: HarborStore, passwords: any PasswordStore = KeychainPasswordStore()) {
        self.store = store
        self.passwords = passwords
    }

    var api: any APIProtocol { store.api }

    /// Whether Jellyfin is in the stores.
    public var isStowed: Bool { status?.storeId != nil }

    /// The store entry of the Jellyfin server.
    public var entry: Schemas.StoreEntry? { store.stores.first { $0.supplyId == Self.serverItem } }

    /// The address for the Mac's browser, such as `http://harbor.local/media`.
    public var serverURL: String? { status?.serverUrls.first }

    /// The address the QR code carries: an IP address works on every device, the Bonjour name only on some.
    public var qrURL: String? {
        guard let urls = status?.serverUrls else { return nil }
        return urls.first { ShareAddresses.isIPAddressURL($0) } ?? urls.first
    }

    /// Jellyfin's web app.
    public var webURL: URL? { serverURL.flatMap { URL(string: $0 + "/web/") } }

    /// Online drives Snug Harbor manages, external ones first, for choosing where media goes.
    public var drives: [Schemas.Dock] {
        store.docks
            .filter { $0.adopted && $0.state == .online }
            .sorted { ($0.kind == .external ? 0 : 1, $0.name) < ($1.kind == .external ? 0 : 1, $1.name) }
    }

    /// The drive suggested for media: an external one, which keeps large files off the internal disk.
    public var suggestedDrive: Schemas.Dock? {
        if let drive = status?.drive, drive.kind == .external { return nil }
        return drives.first { $0.kind == .external && $0.id != status?.drive?.dockId }
    }

    /// A stow plan that adds Jellyfin with its media folders on `dockId`.
    public static func addRequest(dockId: String?) -> Schemas.StowPlanRequest {
        .init(changes: [.add(.init(op: .add, supplyId: serverItem, dockId: dockId))])
    }

    /// A stow plan that moves Jellyfin and its media folders' home to `dockId`. Files already in the folders stay put.
    public func moveRequest(to dockId: String) -> Schemas.StowPlanRequest? {
        entry.map { ManifestModel.moveRequest($0, to: dockId) }
    }

    public func load() async {
        do {
            async let status = APIError.unwrap(api.getMedia()) { try $0.ok.body.json }
            async let people = APIError.unwrap(api.listMediaPeople()) { try $0.ok.body.json.people }
            let (s, p) = try await (status, people)
            self.status = s
            self.people = p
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

    /// Creates a Jellyfin account for `name` and shows its password once.
    @discardableResult
    public func addPerson(_ name: String) async -> Bool {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !name.isEmpty else { return false }
        return await perform {
            let created = try await APIError.unwrap(api.addMediaPerson(body: .json(.init(name: name)))) {
                try $0.created.body.json
            }
            people.append(created.person)
            credentials = created
        }
    }

    /// Removes `person` from the list and turns off their accounts. Their watch logbook stays in Jellyfin.
    public func remove(_ person: Schemas.Person) async {
        await perform {
            _ = try await APIError.unwrap(api.removeMediaPerson(path: .init(personId: person.id))) { try $0.noContent }
            people.removeAll { $0.id == person.id }
        }
    }

    /// Sets a new password for `person` and shows it once.
    public func resetPassword(_ person: Schemas.Person) async {
        await perform {
            credentials = try await APIError.unwrap(api.resetMediaPersonPassword(path: .init(personId: person.id))) {
                try $0.ok.body.json
            }
        }
    }

    /// Lets Snug Harbor switch Jellyfin to `version`: a major upgrade waiting for approval, or a version it rolled back from.
    public func approve(_ version: String) async {
        await perform {
            status = try await APIError.unwrap(api.approveMediaUpgrade(body: .json(.init(version: version)))) {
                try $0.ok.body.json
            }
        }
    }

    /// Goes back to the Jellyfin version and data from before the last version switch.
    public func rollBack() async {
        await perform {
            status = try await APIError.unwrap(api.rollBackMedia()) { try $0.ok.body.json }
        }
    }

    /// Saves the password of Jellyfin's administrator account to the login keychain.
    public func saveAdminPassword() async {
        let saved = await perform {
            let admin = try await APIError.unwrap(api.getMediaAdmin()) { try $0.ok.body.json }
            guard let url = webURL ?? URL(string: "http://harbor.local/media/web/") else { return }
            try passwords.save(password: admin.password, account: admin.username, url: url, label: "Jellyfin")
        }
        savedAdminPassword = saved
    }
}
