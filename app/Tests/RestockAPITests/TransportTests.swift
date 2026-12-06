import Foundation
import OpenAPIRuntime
import RestockAPI
import RestockMock
import Testing

private func socketPath(_ name: String = #function) -> String {
    "/tmp/restock-test-\(ProcessInfo.processInfo.processIdentifier)-\(abs(name.hashValue) % 100_000).sock"
}

@Suite struct TransportTests {
    @Test func concurrentCatalogRequestsAllSucceed() async throws {
        let path = socketPath()
        let (_, server) = try await MockAdminAPI.launch(socketPath: path, fresh: true)
        defer { server.stop() }
        let api = AdminAPI.client(socketPath: path)
        var failures: [String] = []
        for _ in 0..<40 {
            do {
                async let categories = APIError.unwrap(api.listCategories()) { try $0.ok.body.json.categories }
                async let items = APIError.unwrap(api.listCatalogItems()) { try $0.ok.body.json.items }
                async let kits = APIError.unwrap(api.listKits()) { try $0.ok.body.json.kits }
                let (c, i, k) = try await (categories, items, kits)
                #expect(!c.isEmpty && !i.isEmpty && k.count == 4)
            } catch {
                failures.append(String(reflecting: error))
            }
        }
        #expect(failures.isEmpty, "\(failures.count) failures, first: \(failures.first ?? "")")
    }
}
