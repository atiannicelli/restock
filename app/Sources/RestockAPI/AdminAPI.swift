import Foundation
import OpenAPIRuntime

/// Builds clients for the restockd admin API.
public enum AdminAPI {
    /// The socket restockd listens on, owned by `_restock` and readable by the admin group.
    public static let defaultSocketPath = "/Library/Application Support/Restock/run/admin.sock"

    /// The socket path, overridable with `RESTOCK_ADMIN_SOCKET` for development against the mock.
    public static var socketPath: String {
        ProcessInfo.processInfo.environment["RESTOCK_ADMIN_SOCKET"].flatMap { $0.isEmpty ? nil : $0 } ?? defaultSocketPath
    }

    /// The server URL from the contract; the host is ignored on a Unix socket.
    public static let serverURL = URL(string: "http://localhost/v1")!

    public static let configuration = Configuration(dateTranscoder: RFC3339DateTranscoder())

    public static func client(socketPath: String = AdminAPI.socketPath) -> Client {
        Client(serverURL: serverURL, configuration: configuration, transport: UnixSocketTransport(socketPath: socketPath))
    }

    public static func client(transport: any ClientTransport) -> Client {
        Client(serverURL: serverURL, configuration: configuration, transport: transport)
    }
}

/// Reads RFC 3339 timestamps with or without fractional seconds, and writes them without.
public struct RFC3339DateTranscoder: DateTranscoder {
    public init() {}

    public func encode(_ date: Date) throws -> String {
        date.formatted(.iso8601)
    }

    public func decode(_ string: String) throws -> Date {
        if let date = try? Date(string, strategy: .iso8601) { return date }
        if let date = try? Date(string, strategy: Date.ISO8601FormatStyle(includingFractionalSeconds: true)) { return date }
        throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "Expected an RFC 3339 timestamp, got \(string)"))
    }
}
