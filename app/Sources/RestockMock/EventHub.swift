import Foundation
import OpenAPIRuntime
import Synchronization

/// Broadcasts daemon events as server-sent events, keeping the last 1,000 so a client can resume with
/// `Last-Event-ID`.
public final class EventHub: Sendable {
    struct Record {
        var id: Int
        var type: String
        var json: Data
    }

    struct Subscriber {
        var types: Set<String>?
        var continuation: AsyncStream<ArraySlice<UInt8>>.Continuation
    }

    struct Envelope<Payload: Encodable>: Encodable {
        var type: String
        var at: Date
        var data: Payload?
    }

    struct Storage {
        var nextId = 1
        var log: [Record] = []
        var subscribers: [UUID: Subscriber] = [:]
        var keepAlive: Task<Void, Never>?
    }

    public static let capacity = 1000
    let keepAliveInterval: Duration
    private let storage = Mutex(Storage())

    public init(keepAlive: Duration = .seconds(15)) {
        keepAliveInterval = keepAlive
    }

    deinit {
        finishAll()
    }

    public var lastEventId: Int { storage.withLock { $0.nextId - 1 } }
    public var subscriberCount: Int { storage.withLock { $0.subscribers.count } }

    public func publish(_ type: String, _ data: some Encodable, at: Date = Date()) {
        guard let json = try? MockFixtures.encoder.encode(Envelope(type: type, at: at, data: data)) else { return }
        storage.withLock { storage in
            let record = Record(id: storage.nextId, type: type, json: json)
            storage.nextId += 1
            storage.log.append(record)
            if storage.log.count > Self.capacity { storage.log.removeFirst(storage.log.count - Self.capacity) }
            for subscriber in storage.subscribers.values where subscriber.types?.contains(type) ?? true {
                subscriber.continuation.yield(Self.frame(record))
            }
        }
    }

    /// A stream of SSE frames. With a `lastEventID` still in the log, missed events are replayed first; with one
    /// that has fallen out of the log, the stream starts with `resync`.
    public func subscribe(types: Set<String>?, lastEventID: String?) -> AsyncStream<ArraySlice<UInt8>> {
        let (stream, continuation) = AsyncStream.makeStream(of: ArraySlice<UInt8>.self)
        let key = UUID()
        continuation.yield(ArraySlice(": connected\n\n".utf8))
        let resync: Data? = {
            let empty: String? = nil
            return try? MockFixtures.encoder.encode(Envelope(type: "resync", at: Date(), data: empty))
        }()
        storage.withLock { storage in
            if let lastEventID, let last = Int(lastEventID) {
                let oldest = storage.log.first?.id ?? storage.nextId
                if last + 1 >= oldest && last < storage.nextId {
                    for record in storage.log where record.id > last && (types?.contains(record.type) ?? true) {
                        continuation.yield(Self.frame(record))
                    }
                } else if let resync {
                    continuation.yield(Self.frame(Record(id: storage.nextId - 1, type: "resync", json: resync)))
                }
            }
            storage.subscribers[key] = Subscriber(types: types, continuation: continuation)
            if storage.keepAlive == nil {
                storage.keepAlive = Task { [weak self, keepAliveInterval] in
                    while !Task.isCancelled {
                        try? await Task.sleep(for: keepAliveInterval)
                        self?.sendKeepAlive()
                    }
                }
            }
        }
        continuation.onTermination = { [weak self] _ in
            self?.storage.withLock { _ = $0.subscribers.removeValue(forKey: key) }
        }
        return stream
    }

    public func body(types: Set<String>?, lastEventID: String?) -> HTTPBody {
        HTTPBody(subscribe(types: types, lastEventID: lastEventID), length: .unknown, iterationBehavior: .single)
    }

    public func finishAll() {
        let subscribers = storage.withLock { storage in
            storage.keepAlive?.cancel()
            storage.keepAlive = nil
            defer { storage.subscribers.removeAll() }
            return Array(storage.subscribers.values)
        }
        for subscriber in subscribers { subscriber.continuation.finish() }
    }

    private func sendKeepAlive() {
        storage.withLock { storage in
            for subscriber in storage.subscribers.values {
                subscriber.continuation.yield(ArraySlice(": keepalive\n\n".utf8))
            }
        }
    }

    static func frame(_ record: Record) -> ArraySlice<UInt8> {
        var text = "id: \(record.id)\nevent: \(record.type)\ndata: "
        text += String(decoding: record.json, as: UTF8.self)
        text += "\n\n"
        return ArraySlice(text.utf8)
    }
}
