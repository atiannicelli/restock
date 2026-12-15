import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

@MainActor
@Suite struct PhotosTests {
    func photos(runtimeInstalled: String?? = nil, helper: FakePrivilegedHelper = FakePrivilegedHelper())
        async throws -> PhotosModel
    {
        let store = try await connectedStore(helper: helper)
        if let runtimeInstalled, let mock = store.api as? MockAdminAPI {
            await mock.storePhotos(runtimeInstalled: runtimeInstalled)
        }
        let model = PhotosModel(store: store, passwords: FakePasswordStore())
        await model.load()
        return model
    }

    @Test func unstowedImmichNeedsNothingFromTheRuntime() async throws {
        let model = try await photos()
        #expect(model.lastError == nil)
        #expect(!model.isStowed)
        #expect(model.status?.state == .unavailable)
        #expect(model.runtimeAction == nil)
    }

    @Test func stowedImmichIsServedOnItsOwnPort() async throws {
        let model = try await photos(runtimeInstalled: "1.7.1")
        #expect(model.isStowed)
        #expect(model.runtimeAction == nil)
        #expect(model.serverURL?.hasSuffix(":2283") == true)
        #expect(model.webURL?.absoluteString.hasSuffix(":2283/") == true)
        #expect(!model.waitingForLogin)
    }

    @Test func missingRuntimeIsInstalledFromTheStowedPackage() async throws {
        let helper = FakePrivilegedHelper()
        let model = try await photos(runtimeInstalled: .some(nil), helper: helper)
        #expect(model.runtimeAction == .install(version: "1.7.1"))
        await model.installRuntime()
        #expect(model.lastError == nil)
        let package = try #require(model.status?.runtimePackage)
        #expect(helper.calls == [.installContainerRuntime(package)])
    }

    @Test func outdatedRuntimeIsAnUpdate() async throws {
        let model = try await photos(runtimeInstalled: "1.6.0")
        #expect(model.runtimeAction == .update(from: "1.6.0", to: "1.7.1"))
    }

    @Test func failedInstallIsReported() async throws {
        let helper = FakePrivilegedHelper()
        helper.failure = "The package isn't signed by Apple."
        let model = try await photos(runtimeInstalled: .some(nil), helper: helper)
        await model.installRuntime()
        #expect(model.lastError?.contains("signed by Apple") == true)
    }

    @Test func addingImmichStowsItsModelsAndRuntime() async throws {
        let store = try await connectedStore()
        let output = try await store.api.createStowPlan(.init(query: .init(wait: 30), body: .json(PhotosModel.addRequest(dockId: nil))))
        let stowPlan = try output.created.body.json
        #expect(Set(stowPlan.changes.map(\.supplyId)).isSuperset(of: ["immich", "immich-ml-models", "runtime-container"]))
    }
}
