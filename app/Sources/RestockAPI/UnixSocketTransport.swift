import Foundation
import HTTPTypes
import OpenAPIRuntime
import RestockHTTP

/// A `ClientTransport` that speaks HTTP/1.1 to `restockd` over its admin Unix socket.
///
/// Each request opens its own connection and sends `Connection: close`, so a slow response or an event stream never
/// blocks other requests. Response bodies stream as they arrive.
public struct UnixSocketTransport: ClientTransport {
    public var socketPath: String
    public var connectTimeout: Duration

    public init(socketPath: String, connectTimeout: Duration = .seconds(5)) {
        self.socketPath = socketPath
        self.connectTimeout = connectTimeout
    }

    public func send(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID: String
    ) async throws -> (HTTPResponse, HTTPBody?) {
        let payload: [UInt8]
        if let body {
            payload = Array(try await Data(collecting: body, upTo: 512 * 1024 * 1024))
        } else {
            payload = []
        }

        var fields = request.headerFields
        fields[.connection] = "close"
        if body != nil || request.method == .post || request.method == .put || request.method == .patch {
            fields[.contentLength] = String(payload.count)
        }
        fields[.transferEncoding] = nil
        let target = Self.target(baseURL: baseURL, path: request.path ?? "/")

        let stream = SocketStream(path: socketPath)
        try await stream.open(timeout: connectTimeout)
        do {
            try await stream.send(HTTPSerializer.requestHead(method: request.method.rawValue, target: target, authority: "localhost", headerFields: fields) + payload)
            let reader = ResponseReader(stream: stream, method: request.method.rawValue)
            let head = try await reader.readHead()
            guard let status = head.status else { throw HTTPParseError.malformed("status") }
            let response = HTTPResponse(status: status, headerFields: head.headerFields)
            let length: HTTPBody.Length = head.headerFields[.contentLength].flatMap { Int64($0) }.map { .known($0) } ?? .unknown
            if await reader.isComplete {
                stream.close()
                return (response, nil)
            }
            let chunks = AsyncThrowingStream<ArraySlice<UInt8>, any Error> { try await reader.next() }
            return (response, HTTPBody(chunks, length: length, iterationBehavior: .single))
        } catch {
            stream.close()
            throw error
        }
    }

    /// Joins the server URL's path (`/v1`) and the operation path, which includes the query string.
    static func target(baseURL: URL, path: String) -> String {
        var base = baseURL.path(percentEncoded: true)
        if base.hasSuffix("/") { base.removeLast() }
        return base + (path.hasPrefix("/") ? path : "/" + path)
    }
}

/// Reads one response from a socket, keeping body bytes that arrived with the head.
actor ResponseReader {
    private let stream: SocketStream
    private var parser: HTTPMessageParser
    private var pending: [HTTPMessageParser.Event] = []
    private var finished = false

    init(stream: SocketStream, method: String) {
        self.stream = stream
        self.parser = HTTPMessageParser(kind: .response(requestMethod: method))
    }

    deinit {
        stream.close()
    }

    var isComplete: Bool {
        pending.allSatisfy { if case .end = $0 { true } else { false } } && parser.isComplete
    }

    func readHead() async throws -> HTTPMessageHead {
        while true {
            if let index = pending.firstIndex(where: { if case .head = $0 { true } else { false } }),
               case .head(let head) = pending.remove(at: index)
            {
                return head
            }
            try await fill()
        }
    }

    /// The next body slice, or `nil` at the end of the body.
    func next() async throws -> ArraySlice<UInt8>? {
        while true {
            if !pending.isEmpty {
                switch pending.removeFirst() {
                case .body(let bytes):
                    return bytes
                case .end:
                    finished = true
                    stream.close()
                    return nil
                case .head:
                    continue
                }
            }
            if finished { return nil }
            try await fill()
        }
    }

    private func fill() async throws {
        if let data = try await stream.receive() {
            pending += try parser.feed(data)
        } else {
            pending += try parser.finish()
            if pending.isEmpty { throw SocketError.closed }
        }
    }
}
