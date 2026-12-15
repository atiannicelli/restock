import Foundation
import OpenAPIRuntime
import HarborAPI
import HarborMock
import Testing

private func socketPath(_ name: String = #function) -> String {
    "/tmp/harbor-test-\(ProcessInfo.processInfo.processIdentifier)-\(abs(name.hashValue) % 100_000).sock"
}

@Suite struct TransportTests {
    @Test func concurrentManifestRequestsAllSucceed() async throws {
        let path = socketPath()
        let (_, server) = try await MockAdminAPI.launch(socketPath: path, fresh: true)
        defer { server.stop() }
        let api = AdminAPI.client(socketPath: path)
        var failures: [String] = []
        for _ in 0..<40 {
            do {
                async let categories = APIError.unwrap(api.listCategories()) { try $0.ok.body.json.categories }
                async let items = APIError.unwrap(api.listSupplies()) { try $0.ok.body.json.items }
                async let loadouts = APIError.unwrap(api.listLoadouts()) { try $0.ok.body.json.loadouts }
                let (c, i, k) = try await (categories, items, loadouts)
                #expect(!c.isEmpty && !i.isEmpty && k.count == 4)
            } catch {
                failures.append(String(reflecting: error))
            }
        }
        #expect(failures.isEmpty, "\(failures.count) failures, first: \(failures.first ?? "")")
    }
}
