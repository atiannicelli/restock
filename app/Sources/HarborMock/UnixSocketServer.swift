import Foundation
import HTTPTypes
import Network
import OpenAPIRuntime
import HarborHTTP
import Synchronization

/// An HTTP/1.1 server on a Unix domain socket that serves generated `APIProtocol` handlers.
///
/// One request per connection, like harbord's admin socket. Responses with a known length are sent with
/// `Content-Length`; streamed bodies (the event stream) are sent chunked.
public final class UnixSocketServer: ServerTransport, Sendable {
    public typealias Handler = @Sendable (HTTPRequest, HTTPBody?, ServerRequestMetadata) async throws -> (
        HTTPResponse, HTTPBody?
    )

    private struct Route: Sendable {
        enum Segment: Sendable, Equatable {
            case literal(String)
            case parameter(String)
        }

        var method: HTTPRequest.Method
        var segments: [Segment]
        var handler: Handler

        func match(method: HTTPRequest.Method, path: [Substring]) -> [String: Substring]? {
            guard method == self.method, path.count == segments.count else { return nil }
            var parameters: [String: Substring] = [:]
            for (segment, value) in zip(segments, path) {
                switch segment {
                case .literal(let literal): if literal != value { return nil }
                case .parameter(let name): parameters[name] = Substring(value.removingPercentEncoding ?? String(value))
                }
            }
            return parameters
        }
    }

    public let path: String
    private let routes = Mutex<[Route]>([])
    private let listener: NWListener
    private let queue = DispatchQueue(label: "io.github.atiannicelli.snug-harbor.mock-server")
    private let connections = Mutex<[ObjectIdentifier: Task<Void, Never>]>([:])

    public init(path: String) throws {
        self.path = path
        try? FileManager.default.removeItem(atPath: path)
        let parameters = NWParameters.tcp
        parameters.requiredLocalEndpoint = .unix(path: path)
        parameters.allowLocalEndpointReuse = true
        listener = try NWListener(using: parameters)
    }

    public func register(_ handler: @escaping Handler, method: HTTPRequest.Method, path: String) throws {
        let segments = path.split(separator: "/").map { part -> Route.Segment in
            part.hasPrefix("{") && part.hasSuffix("}") ? .parameter(String(part.dropFirst().dropLast())) : .literal(String(part))
        }
        routes.withLock { $0.append(Route(method: method, segments: segments, handler: handler)) }
    }

    /// Starts listening and returns once the socket file exists.
    public func start() async throws {
        let resumed = Mutex(false)
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
            @Sendable func resume(_ result: Result<Void, any Error>) {
                let first = resumed.withLock { done in
                    defer { done = true }
                    return !done
                }
                if first { continuation.resume(with: result) }
            }
            listener.stateUpdateHandler = { state in
                switch state {
                case .ready: resume(.success(()))
                case .failed(let error), .waiting(let error): resume(.failure(error))
                case .cancelled: resume(.failure(CancellationError()))
                default: break
                }
            }
            listener.newConnectionHandler = { [weak self] connection in
                self?.accept(connection)
            }
            listener.start(queue: queue)
        }
    }

    public func stop() {
        listener.cancel()
        let tasks = connections.withLock { tasks in
            defer { tasks.removeAll() }
            return Array(tasks.values)
        }
        tasks.forEach { $0.cancel() }
        try? FileManager.default.removeItem(atPath: path)
    }

    private func accept(_ connection: NWConnection) {
        let key = ObjectIdentifier(connection)
        let task = Task { [weak self] in
            let socket = SocketStream(connection: connection)
            defer {
                socket.close()
                _ = self?.connections.withLock { $0.removeValue(forKey: key) }
            }
            do {
                try await socket.open()
                try await self?.serve(socket)
            } catch {}
        }
        connections.withLock { $0[key] = task }
    }

    private func serve(_ socket: SocketStream) async throws {
        var parser = HTTPMessageParser(kind: .request)
        var head: HTTPMessageHead?
        var body: [UInt8] = []
        var complete = false
        while !complete {
            guard let data = try await socket.receive() else {
                for event in try parser.finish() { if case .end = event { complete = true } }
                if !complete { return }
                break
            }
            for event in try parser.feed(data) {
                switch event {
                case .head(let parsed): head = parsed
                case .body(let bytes): body.append(contentsOf: bytes)
                case .end: complete = true
                }
            }
        }
        guard let head, let line = head.requestLine else { return }
        let (response, responseBody) = await respond(method: line.method, target: line.target, head: head, body: body)
        try await write(response, body: responseBody, to: socket)
    }

    private func respond(method: String, target: String, head: HTTPMessageHead, body: [UInt8]) async -> (
        HTTPResponse, HTTPBody?
    ) {
        var fields = head.headerFields
        let authority = fields[.init("Host")!] ?? "localhost"
        fields[.init("Host")!] = nil
        let request = HTTPRequest(
            method: HTTPRequest.Method(method) ?? .get,
            scheme: nil,
            authority: authority,
            path: target,
            headerFields: fields
        )
        let pathOnly = target.split(separator: "?", maxSplits: 1).first ?? ""
        let segments = pathOnly.split(separator: "/")
        let candidates = routes.withLock { $0 }
        guard let method = request.method as HTTPRequest.Method? else { return problem(.badRequest, "bad_request") }
        var matched: (Handler, [String: Substring])?
        var pathExists = false
        for route in candidates {
            if route.match(method: route.method, path: segments) != nil { pathExists = true }
            if let parameters = route.match(method: method, path: segments) {
                matched = (route.handler, parameters)
                break
            }
        }
        guard let (handler, parameters) = matched else {
            return pathExists ? problem(.methodNotAllowed, "method_not_allowed") : problem(.notFound, "not_found")
        }
        do {
            let requestBody = body.isEmpty ? nil : HTTPBody(body)
            return try await handler(request, requestBody, ServerRequestMetadata(pathParameters: parameters))
        } catch {
            let underlying = (error as? ServerError)?.underlyingError ?? error
            if underlying is DecodingError || "\(type(of: underlying))".contains("RuntimeError") {
                return problem(.unprocessableContent, "invalid_params", detail: "\(underlying)")
            }
            return problem(.internalServerError, "internal", detail: "\(underlying)")
        }
    }

    private func problem(_ status: HTTPResponse.Status, _ code: String, detail: String? = nil) -> (HTTPResponse, HTTPBody?) {
        var object: [String: Any] = [
            "type": "https://atiannicelli.github.io/snug-harbor/problems/\(code)",
            "title": status.reasonPhrase,
            "status": status.code,
            "code": code,
        ]
        if let detail { object["detail"] = detail }
        let data = (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
        var response = HTTPResponse(status: status)
        response.headerFields[.contentType] = "application/problem+json"
        return (response, HTTPBody(data))
    }

    private func write(_ response: HTTPResponse, body: HTTPBody?, to socket: SocketStream) async throws {
        var fields = response.headerFields
        fields[.connection] = "close"
        switch body?.length {
        case .known(let length)?:
            fields[.contentLength] = String(length)
            fields[.transferEncoding] = nil
            var bytes = HTTPSerializer.responseHead(status: response.status, headerFields: fields)
            if let body { bytes += try await [UInt8](collecting: body, upTo: .max) }
            try await socket.send(bytes)
        case .unknown?:
            fields[.contentLength] = nil
            fields[.transferEncoding] = "chunked"
            try await socket.send(HTTPSerializer.responseHead(status: response.status, headerFields: fields))
            if let body {
                for try await chunk in body where !chunk.isEmpty {
                    try await socket.send(HTTPSerializer.chunk(chunk))
                }
            }
            try await socket.send(HTTPSerializer.lastChunk)
        case nil:
            fields[.contentLength] = "0"
            try await socket.send(HTTPSerializer.responseHead(status: response.status, headerFields: fields))
        }
    }
}
