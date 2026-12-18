import Foundation
import OpenAPIRuntime
import HarborAPI

/// The mock's Jellyfin: set up, with sample libraries, a backup to roll back to and no Time Machine destination.
struct MockMedia: Sendable {
    var people: [Schemas.Person] = []
    var pending: Schemas.MediaUpgrade.PendingPayload?
    var rolledBack: Schemas.MediaUpgrade.RolledBackPayload?
    var backup: Schemas.MediaBackup?

    init(now: Date = Date()) {
        backup = .init(version: "12.3", at: now.addingTimeInterval(-13 * 86400), canRollBack: true)
    }
}

extension MockAdminAPI {
    static let mediaLibraries: [(name: String, kind: String, count: Int)] = [
        ("Movies", "movies", 214), ("TV", "tvshows", 38), ("Music", "music", 1520), ("Audiobooks", "books", 71),
    ]

    var mediaEntry: Schemas.StoreEntry? { state.stores.first { $0.supplyId == "jellyfin" } }

    func mediaNotReady() -> Components.Responses.MediaNotReady {
        .init(body: .applicationProblemJson(Self.problem(
            "media_not_ready", 503, "Jellyfin isn't ready", detail: "Jellyfin isn't stowed and set up yet.")))
    }

    var mediaStatus: Schemas.MediaStatus {
        guard let entry = mediaEntry else {
            return Schemas.MediaStatus(
                state: .unavailable, stateReason: "Jellyfin is not stowed", path: "/media/", serverUrls: [],
                folders: [], setup: .init(done: false), upgrade: .init(), libraries: [])
        }
        let dock = state.docks.first { $0.id == entry.dockId }
        let online = dock?.state != .offline
        let root = dock?.kind == ._internal ? "/Users/Shared/SnugHarbor/Media" : "\(dock?.mountPoint ?? "/Volumes/Media")/SnugHarbor/Media"
        let service = state.services.first { $0.id == .jellyfin }
        let running = online && service?.state == .running
        let base = state.lan.urls.map { ($0.hasSuffix("/") ? String($0.dropLast()) : $0) + "/media" }
        let tm = Schemas.TimeMachine(
            state: .noDestination, excluded: [],
            message: "Time Machine isn't set up, so your media and Jellyfin's data aren't backed up.", checkedAt: Date())
        return Schemas.MediaStatus(
            state: running ? .running : online ? (service?.state ?? .stopped) : .unavailable,
            stateReason: online ? nil : "The media drive is offline", storeId: entry.id,
            version: media.rolledBack?.to ?? entry.version, path: "/media/", serverUrls: base,
            drive: dock.map {
                .init(dockId: $0.id, name: $0.name, kind: $0.kind == ._internal ? ._internal : .external, online: online,
                      capacityBytes: $0.capacityBytes, freeBytes: $0.freeBytes, mediaBytes: 612_400_000_000, mediaFiles: 1843)
            },
            folders: online ? Self.mediaLibraries.map { .init(library: $0.name, path: "\(root)/\($0.name)") } : [],
            setup: .init(
                done: true, at: Date().addingTimeInterval(-13 * 86400), adminUser: "harbor",
                householdUser: "Household"),
            upgrade: .init(pending: media.pending, rolledBack: media.rolledBack),
            backup: media.backup, timeMachine: tm,
            libraries: running
                ? Self.mediaLibraries.map { .init(id: "lib-\($0.name.lowercased())", name: $0.name, kind: $0.kind, itemCount: $0.count) }
                : [])
    }

    var mediaReady: Bool { mediaStatus.state == .running }

    static func mediaPassword() -> String {
        let alphabet = Array("abcdefghjkmnpqrstuvwxyz23456789")
        return String((0..<16).map { _ in alphabet.randomElement()! })
    }

    public func getMedia(_ input: Operations.GetMedia.Input) async throws -> Operations.GetMedia.Output {
        .ok(.init(body: .json(mediaStatus)))
    }

    public func getMediaAdmin(_ input: Operations.GetMediaAdmin.Input) async throws -> Operations.GetMediaAdmin.Output {
        guard mediaReady else { return .serviceUnavailable(mediaNotReady()) }
        return .ok(.init(body: .json(.init(username: "harbor", password: "mock-admin-password"))))
    }

    public func listMediaPeople(_ input: Operations.ListMediaPeople.Input) async throws -> Operations.ListMediaPeople.Output {
        .ok(.init(body: .json(.init(people: media.people))))
    }

    public func addMediaPerson(_ input: Operations.AddMediaPerson.Input) async throws -> Operations.AddMediaPerson.Output {
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        let name = body.name.trimmingCharacters(in: .whitespaces)
        guard !name.isEmpty, name.count <= 64 else {
            return .unprocessableContent(Self.invalid("/name", "Enter a name of 1 to 64 characters."))
        }
        guard mediaReady else { return .serviceUnavailable(mediaNotReady()) }
        let taken = ["harbor", "household"] + media.people.map { $0.name.lowercased() }
        guard !taken.contains(name.lowercased()) else {
            return .conflict(Self.conflict(Self.problem(
                "person_exists", 409, "That name is taken", detail: "\(name) is already on the People list.")))
        }
        let person = Schemas.Person(
            id: newId("per"), name: name, createdAt: Date(),
            accounts: .init(
                jellyfin: .init(userId: UUID().uuidString.lowercased(), username: name),
                immich: photosEntry == nil ? nil : .init(
                    userId: UUID().uuidString.lowercased(),
                    username: name.lowercased().filter { $0.isLetter || $0.isNumber } + "@harbor.local"),
                kolibri: nil))
        media.people.append(person)
        return .created(.init(body: .json(.init(person: person, password: Self.mediaPassword()))))
    }

    public func removeMediaPerson(_ input: Operations.RemoveMediaPerson.Input) async throws -> Operations.RemoveMediaPerson.Output {
        guard let index = media.people.firstIndex(where: { $0.id == input.path.personId }) else {
            return .notFound(Self.notFound("person"))
        }
        guard mediaReady else { return .serviceUnavailable(mediaNotReady()) }
        media.people.remove(at: index)
        return .noContent(.init())
    }

    public func resetMediaPersonPassword(
        _ input: Operations.ResetMediaPersonPassword.Input
    ) async throws -> Operations.ResetMediaPersonPassword.Output {
        guard let person = media.people.first(where: { $0.id == input.path.personId }) else {
            return .notFound(Self.notFound("person"))
        }
        guard mediaReady else { return .serviceUnavailable(mediaNotReady()) }
        return .ok(.init(body: .json(.init(person: person, password: Self.mediaPassword()))))
    }

    public func approveMediaUpgrade(_ input: Operations.ApproveMediaUpgrade.Input) async throws -> Operations.ApproveMediaUpgrade.Output {
        guard case .json(let body) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        if media.pending?.to == body.version {
            media.pending = nil
        } else if media.rolledBack?.from == body.version {
            media.rolledBack = nil
        } else {
            return .conflict(Self.conflict(Self.problem(
                "media_no_upgrade", 409, "Nothing to approve", detail: "No Jellyfin \(body.version) is waiting for approval.")))
        }
        return .ok(.init(body: .json(mediaStatus)))
    }

    public func rollBackMedia(_ input: Operations.RollBackMedia.Input) async throws -> Operations.RollBackMedia.Output {
        guard let entry = mediaEntry, let version = entry.version else {
            return .conflict(Self.conflict(Self.problem("media_not_stowed", 409, "Jellyfin isn't stowed")))
        }
        guard media.rolledBack == nil else {
            return .conflict(Self.conflict(Self.problem("media_rolled_back", 409, "Already rolled back")))
        }
        guard let backup = media.backup, backup.canRollBack else {
            return .conflict(Self.conflict(Self.problem(
                "media_no_backup", 409, "No backup", detail: "There's no earlier Jellyfin version to go back to.")))
        }
        media.rolledBack = .init(from: version, to: backup.version, at: Date())
        media.backup?.canRollBack = false
        return .ok(.init(body: .json(mediaStatus)))
    }
}
