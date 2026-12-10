import Foundation
import RestockAPI
import RestockKit
import RestockMock
import Testing

final class FakePasswordStore: PasswordStore, @unchecked Sendable {
    private let lock = NSLock()
    private var saved: [(password: String, account: String, url: URL)] = []

    var entries: [(password: String, account: String, url: URL)] { lock.withLock { saved } }

    func save(password: String, account: String, url: URL, label: String) throws {
        lock.withLock { saved.append((password, account, url)) }
    }
}

@MainActor
func mediaModel(fresh: Bool = false, passwords: any PasswordStore = FakePasswordStore()) async throws -> MediaModel {
    let model = MediaModel(store: try await connectedStore(fresh: fresh), passwords: passwords)
    await model.load()
    return model
}

@MainActor
@Suite struct MediaTests {
    @Test func stockedJellyfinReportsItsAddresses() async throws {
        let model = try await mediaModel()
        #expect(model.lastError == nil)
        #expect(model.isStocked)
        #expect(model.status?.state == .running)
        #expect(model.status?.folders.map(\.library) == ["Movies", "TV", "Music", "Audiobooks"])
        #expect(model.serverURL == "http://restock.local/media")
        #expect(model.webURL?.absoluteString == "http://restock.local/media/web/")
        #expect(model.qrURL == "http://192.168.1.20/media")
        #expect(model.status?.drive?.kind == .external)
        #expect(model.suggestedDrive == nil)
    }

    @Test func peopleGetAccountsWithPasswordsShownOnce() async throws {
        let model = try await mediaModel()
        #expect(await model.addPerson("  Sam "))
        let first = try #require(model.credentials)
        #expect(first.person.name == "Sam")
        #expect(first.person.accounts.jellyfin?.username == "Sam")
        #expect(model.people.map(\.name) == ["Sam"])

        model.credentials = nil
        #expect(await model.addPerson("sam") == false)
        #expect(model.lastError?.contains("already") == true)
        #expect(model.credentials == nil)

        await model.resetPassword(first.person)
        #expect(model.lastError == nil)
        #expect(model.credentials?.person.id == first.person.id)
        #expect(model.credentials?.password != first.password)

        await model.remove(first.person)
        #expect(model.people.isEmpty)
        await model.load()
        #expect(model.people.isEmpty)
    }

    @Test func adminPasswordIsSavedForTheWebApp() async throws {
        let passwords = FakePasswordStore()
        let model = try await mediaModel(passwords: passwords)
        await model.saveAdminPassword()
        #expect(model.savedAdminPassword)
        let saved = try #require(passwords.entries.first)
        #expect(saved.account == "restock")
        #expect(saved.url.absoluteString == "http://restock.local/media/web/")
        #expect(!saved.password.isEmpty)
    }

    @Test func rollingBackHoldsTheVersionUntilApproved() async throws {
        let model = try await mediaModel()
        let backup = try #require(model.status?.backup)
        #expect(backup.canRollBack)

        await model.rollBack()
        let rolledBack = try #require(model.status?.upgrade.rolledBack)
        #expect(rolledBack.to == backup.version)
        #expect(model.status?.version == backup.version)
        #expect(model.status?.backup?.canRollBack == false)

        await model.rollBack()
        #expect(model.lastError != nil)

        await model.approve(rolledBack.from)
        #expect(model.lastError == nil)
        #expect(model.status?.upgrade.rolledBack == nil)
        #expect(model.status?.version == rolledBack.from)
    }

    @Test func peopleWaitForJellyfin() async throws {
        let model = try await mediaModel(fresh: true)
        #expect(!model.isStocked)
        #expect(model.status?.state == .unavailable)
        #expect(await model.addPerson("Sam") == false)
        #expect(model.lastError == "Jellyfin isn't stocked and set up yet.")
    }
}
