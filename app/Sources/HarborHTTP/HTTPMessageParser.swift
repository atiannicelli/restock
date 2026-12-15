import HTTPTypes

/// The start line and header fields of an HTTP/1.1 request or response.
public struct HTTPMessageHead: Sendable, Equatable {
    public var startLine: [String]
    public var headerFields: HTTPFields

    public init(startLine: [String], headerFields: HTTPFields) {
        self.startLine = startLine
        self.headerFields = headerFields
    }

    /// The status of a response head.
    public var status: HTTPResponse.Status? {
        guard startLine.count >= 2, let code = Int(startLine[1]) else { return nil }
        let reason = startLine.count > 2 ? startLine[2] : ""
        return HTTPResponse.Status(code: code, reasonPhrase: reason)
    }

    /// The method and request target of a request head.
    public var requestLine: (method: String, target: String)? {
        guard startLine.count == 3 else { return nil }
        return (startLine[0], startLine[1])
    }
}

public enum HTTPParseError: Error, Equatable, Sendable {
    case malformed(String)
    case headTooLarge
    case unexpectedEnd
}

/// An incremental HTTP/1.1 parser for one message.
///
/// Feed it bytes as they arrive; it returns the head once, then body slices, then `.end`. Bodies are framed by
/// `Transfer-Encoding: chunked`, `Content-Length` or, for responses only, the end of the connection.
public struct HTTPMessageParser: Sendable {
    public enum Kind: Sendable {
        case request
        case response(requestMethod: String)
    }

    public enum Event: Sendable, Equatable {
        case head(HTTPMessageHead)
        case body(ArraySlice<UInt8>)
        case end
    }

    private enum State: Sendable {
        case head
        case fixed(remaining: Int)
        case chunkSize
        case chunkData(remaining: Int)
        case chunkDataEnd
        case trailers
        case untilClose
        case done
    }

    public static let maximumHeadSize = 64 * 1024

    private let kind: Kind
    private var state: State = .head
    private var buffer: [UInt8] = []
    private var offset = 0

    public init(kind: Kind) {
        self.kind = kind
    }

    public var isComplete: Bool {
        if case .done = state { return true }
        return false
    }

    public mutating func feed(_ bytes: some Collection<UInt8>) throws -> [Event] {
        buffer.append(contentsOf: bytes)
        var events: [Event] = []
        while try step(into: &events) {}
        compact()
        return events
    }

    /// Call when the peer closes the connection.
    public mutating func finish() throws -> [Event] {
        switch state {
        case .untilClose:
            state = .done
            return [.end]
        case .done:
            return []
        default:
            throw HTTPParseError.unexpectedEnd
        }
    }

    private var available: Int { buffer.count - offset }

    private mutating func compact() {
        if offset > 0 && offset == buffer.count {
            buffer.removeAll(keepingCapacity: true)
            offset = 0
        } else if offset > 64 * 1024 {
            buffer.removeFirst(offset)
            offset = 0
        }
    }

    private mutating func readLine() throws -> String? {
        var index = offset
        while index + 1 < buffer.count {
            if buffer[index] == 13 && buffer[index + 1] == 10 {
                let line = String(decoding: buffer[offset..<index], as: UTF8.self)
                offset = index + 2
                return line
            }
            index += 1
        }
        if available > Self.maximumHeadSize { throw HTTPParseError.headTooLarge }
        return nil
    }

    private mutating func step(into events: inout [Event]) throws -> Bool {
        switch state {
        case .head:
            guard let end = headEnd() else {
                if available > Self.maximumHeadSize { throw HTTPParseError.headTooLarge }
                return false
            }
            let text = String(decoding: buffer[offset..<end], as: UTF8.self)
            offset = end + 4
            let head = try parseHead(text)
            events.append(.head(head))
            state = try bodyState(for: head)
            if case .done = state { events.append(.end) }
            return true
        case .fixed(let remaining):
            if remaining == 0 {
                state = .done
                events.append(.end)
                return false
            }
            guard available > 0 else { return false }
            let count = min(remaining, available)
            events.append(.body(ArraySlice(buffer[offset..<offset + count])))
            offset += count
            state = .fixed(remaining: remaining - count)
            return true
        case .chunkSize:
            guard let line = try readLine() else { return false }
            let sizeText = line.split(separator: ";", maxSplits: 1).first.map(String.init) ?? ""
            guard let size = Int(sizeText.trimmingCharacters(in: " \t"), radix: 16), size >= 0 else {
                throw HTTPParseError.malformed("chunk size \(line)")
            }
            state = size == 0 ? .trailers : .chunkData(remaining: size)
            return true
        case .chunkData(let remaining):
            guard available > 0 else { return false }
            let count = min(remaining, available)
            events.append(.body(ArraySlice(buffer[offset..<offset + count])))
            offset += count
            state = remaining == count ? .chunkDataEnd : .chunkData(remaining: remaining - count)
            return true
        case .chunkDataEnd:
            guard available >= 2 else { return false }
            guard buffer[offset] == 13, buffer[offset + 1] == 10 else { throw HTTPParseError.malformed("chunk end") }
            offset += 2
            state = .chunkSize
            return true
        case .trailers:
            guard let line = try readLine() else { return false }
            if line.isEmpty {
                state = .done
                events.append(.end)
                return false
            }
            return true
        case .untilClose:
            guard available > 0 else { return false }
            events.append(.body(ArraySlice(buffer[offset...])))
            offset = buffer.count
            return false
        case .done:
            return false
        }
    }

    private func headEnd() -> Int? {
        guard available >= 4 else { return nil }
        var index = offset
        while index + 3 < buffer.count {
            if buffer[index] == 13 && buffer[index + 1] == 10 && buffer[index + 2] == 13 && buffer[index + 3] == 10 {
                return index
            }
            index += 1
        }
        return nil
    }

    private func parseHead(_ text: String) throws -> HTTPMessageHead {
        var lines = text.components(separatedBy: "\r\n")
        guard !lines.isEmpty else { throw HTTPParseError.malformed("empty head") }
        let first = lines.removeFirst()
        let parts = first.split(separator: " ", maxSplits: 2, omittingEmptySubsequences: false).map(String.init)
        switch kind {
        case .request:
            guard parts.count == 3, parts[2].hasPrefix("HTTP/1.") else { throw HTTPParseError.malformed(first) }
        case .response:
            guard parts.count >= 2, parts[0].hasPrefix("HTTP/1."), Int(parts[1]) != nil else {
                throw HTTPParseError.malformed(first)
            }
        }
        var fields = HTTPFields()
        for line in lines where !line.isEmpty {
            guard let colon = line.firstIndex(of: ":") else { throw HTTPParseError.malformed(line) }
            let name = String(line[..<colon])
            let value = line[line.index(after: colon)...].trimmingCharacters(in: " \t")
            guard let fieldName = HTTPField.Name(name) else { throw HTTPParseError.malformed(line) }
            fields.append(HTTPField(name: fieldName, value: value))
        }
        return HTTPMessageHead(startLine: parts, headerFields: fields)
    }

    private func bodyState(for head: HTTPMessageHead) throws -> State {
        if case .response(let method) = kind {
            let code = head.status?.code ?? 0
            if method == "HEAD" || (100..<200).contains(code) || code == 204 || code == 304 {
                return .done
            }
        }
        if let encoding = head.headerFields[.transferEncoding] {
            guard encoding.lowercased().contains("chunked") else {
                throw HTTPParseError.malformed("transfer-encoding \(encoding)")
            }
            return .chunkSize
        }
        if let length = head.headerFields[.contentLength] {
            guard let count = Int(length), count >= 0 else { throw HTTPParseError.malformed("content-length") }
            return count == 0 ? .done : .fixed(remaining: count)
        }
        if case .response = kind { return .untilClose }
        return .done
    }
}

private extension String {
    func trimmingCharacters(in set: String) -> String {
        var view = Substring(self)
        while let first = view.first, set.contains(first) { view = view.dropFirst() }
        while let last = view.last, set.contains(last) { view = view.dropLast() }
        return String(view)
    }
}

private extension Substring {
    func trimmingCharacters(in set: String) -> String { String(self).trimmingCharacters(in: set) }
}

/// Writes HTTP/1.1 heads and chunked body framing.
public enum HTTPSerializer {
    public static func requestHead(method: String, target: String, authority: String, headerFields: HTTPFields) -> [UInt8] {
        head(startLine: "\(method) \(target) HTTP/1.1\r\nHost: \(authority)", headerFields: headerFields)
    }

    public static func responseHead(status: HTTPResponse.Status, headerFields: HTTPFields) -> [UInt8] {
        head(startLine: "HTTP/1.1 \(status.code) \(status.reasonPhrase)", headerFields: headerFields)
    }

    public static func chunk(_ bytes: some Collection<UInt8>) -> [UInt8] {
        guard !bytes.isEmpty else { return [] }
        var out = Array(String(bytes.count, radix: 16).utf8) + [13, 10]
        out.append(contentsOf: bytes)
        out.append(contentsOf: [13, 10])
        return out
    }

    public static let lastChunk: [UInt8] = Array("0\r\n\r\n".utf8)

    private static func head(startLine: String, headerFields: HTTPFields) -> [UInt8] {
        var text = startLine + "\r\n"
        for field in headerFields {
            text += "\(field.name.rawName): \(field.value)\r\n"
        }
        text += "\r\n"
        return Array(text.utf8)
    }
}
