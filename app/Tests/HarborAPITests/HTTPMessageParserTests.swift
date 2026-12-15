import HarborHTTP
import Testing

@Suite struct HTTPMessageParserTests {
    private func parse(_ chunks: [String], method: String = "GET", finish: Bool = false) throws -> (HTTPMessageHead?, String, Bool) {
        var parser = HTTPMessageParser(kind: .response(requestMethod: method))
        var events: [HTTPMessageParser.Event] = []
        for chunk in chunks { events += try parser.feed(Array(chunk.utf8)) }
        if finish { events += try parser.finish() }
        var head: HTTPMessageHead?
        var body: [UInt8] = []
        var ended = false
        for event in events {
            switch event {
            case .head(let h): head = h
            case .body(let bytes): body += bytes
            case .end: ended = true
            }
        }
        return (head, String(decoding: body, as: UTF8.self), ended)
    }

    @Test func contentLengthBody() throws {
        let (head, body, ended) = try parse(["HTTP/1.1 200 OK\r\nContent-Length: 5\r\nContent-Type: text/plain\r\n\r\nhello"])
        #expect(head?.status?.code == 200)
        #expect(head?.headerFields[.contentType] == "text/plain")
        #expect(body == "hello")
        #expect(ended)
    }

    @Test func headAndBodySplitAcrossFeeds() throws {
        let (head, body, ended) = try parse(["HTTP/1.1 404 Not", " Found\r\nContent-Le", "ngth: 3\r\n\r", "\nab", "c"])
        #expect(head?.status?.code == 404)
        #expect(body == "abc")
        #expect(ended)
    }

    @Test func chunkedBody() throws {
        let (_, body, ended) = try parse([
            "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n",
            "4\r\nWiki\r\n", "5\r\npedia\r\n", "0\r\n\r\n",
        ])
        #expect(body == "Wikipedia")
        #expect(ended)
    }

    @Test func bodyUntilCloseEndsOnFinish() throws {
        let (_, open, endedEarly) = try parse(["HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\ndata: 1\n\n"])
        #expect(open == "data: 1\n\n")
        #expect(!endedEarly)
        let (_, body, ended) = try parse(["HTTP/1.1 200 OK\r\n\r\ndata: 1\n\n"], finish: true)
        #expect(body == "data: 1\n\n")
        #expect(ended)
    }

    @Test func noBodyForHeadOrNoContent() throws {
        let (_, headBody, headEnded) = try parse(["HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n"], method: "HEAD")
        #expect(headBody.isEmpty && headEnded)
        let (_, body, ended) = try parse(["HTTP/1.1 204 No Content\r\n\r\n"])
        #expect(body.isEmpty && ended)
    }

    @Test func truncatedFixedBodyFailsOnFinish() {
        #expect(throws: HTTPParseError.unexpectedEnd) {
            try parse(["HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\nabc"], finish: true)
        }
    }

    @Test func malformedStatusLineThrows() {
        #expect(throws: HTTPParseError.self) { try parse(["NOT HTTP\r\n\r\n"]) }
    }

    @Test func parsesRequests() throws {
        var parser = HTTPMessageParser(kind: .request)
        let events = try parser.feed(Array("POST /v1/stow_plans?x=1 HTTP/1.1\r\nHost: localhost\r\nContent-Length: 2\r\n\r\n{}".utf8))
        guard case .head(let head) = events.first else { Issue.record("no head"); return }
        #expect(head.requestLine?.method == "POST")
        #expect(head.requestLine?.target == "/v1/stow_plans?x=1")
        #expect(parser.isComplete)
    }
}
