import Foundation
import OpenAPIRuntime
import RestockAPI
import RestockHTTP
import RestockMock
import Testing

private func socketPath(_ name: String = #function) -> String {
    "/tmp/restock-test-\(ProcessInfo.processInfo.processIdentifier)-\(abs(name.hashValue) % 100_000).sock"
}

@Suite struct ClientTests {
    @Test func decodesTypedResponses() async throws {
        let path = socketPath()
        let (_, server) = try await MockAdminAPI.launch(socketPath: path)
        defer { server.stop() }
        let api = AdminAPI.client(socketPath: path)
        let system = try await APIError.unwrap(api.getSystem()) { try $0.ok.body.json }
        #expect(system.setupCompletedAt != nil)
        let stock = try await APIError.unwrap(api.listStock()) { try $0.ok.body.json.entries }
        #expect(!stock.isEmpty)
        let entry = try await APIError.unwrap(api.getStockEntry(path: .init(stockId: stock[0].id))) { try $0.ok.body.json }
        #expect(entry.id == stock[0].id)
    }

    @Test func problemResponsesBecomeAPIErrors() async throws {
        let path = socketPath()
        let (_, server) = try await MockAdminAPI.launch(socketPath: path)
        defer { server.stop() }
        let api = AdminAPI.client(socketPath: path)
        let error = await #expect(throws: APIError.self) {
            try await APIError.unwrap(api.getStockEntry(path: .init(stockId: "stk_missing"))) { try $0.ok.body.json }
        }
        #expect(error?.status == 404)
        #expect(error?.code == "not_found")
        #expect(error?.errorDescription?.isEmpty == false)
    }

    @Test func missingSocketIsUnavailable() async throws {
        let api = AdminAPI.client(socketPath: "/tmp/restock-test-nothing-here.sock")
        let thrown = await #expect(throws: ClientError.self) { try await api.getHealth() }
        guard case .unavailable(let path, _) = thrown?.underlyingError as? SocketError else { Issue.record("expected unavailable, got \(String(describing: thrown?.underlyingError))"); return }
        #expect(path == "/tmp/restock-test-nothing-here.sock")
    }

    @Test func eventStreamDeliversLiveEvents() async throws {
        let path = socketPath()
        let (_, server) = try await MockAdminAPI.launch(socketPath: path)
        defer { server.stop() }
        let api = AdminAPI.client(socketPath: path)
        let stream = AdminEventStream(api: api, types: [.lan_state]).elements()
        var iterator = stream.makeAsyncIterator()
        guard case .connected = await iterator.next() else { Issue.record("expected connected"); return }
        _ = try await APIError.unwrap(api.setSharing(body: .json(.init(enabled: true)))) { try $0.ok.body.json }
        guard case .event(let event) = await iterator.next() else { Issue.record("expected an event"); return }
        #expect(event.type == .lan_state)
        guard case .lan_state(let lan) = event else { return }
        #expect(lan.value2.data.sharing)
    }
}
