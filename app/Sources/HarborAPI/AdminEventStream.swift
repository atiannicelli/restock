import Foundation
import OpenAPIRuntime

/// A live feed of daemon events that reconnects with `Last-Event-ID` after the connection drops.
public struct AdminEventStream: Sendable {
    public enum Element: Sendable {
        case connected
        case event(Components.Schemas.Event)
        /// The connection dropped; the stream retries after the delay.
        case disconnected(any Error, retryIn: Duration)
    }

    private let api: any APIProtocol
    private let types: [Components.Schemas.EventType]?
    private let retry: @Sendable (Int) -> Duration

    public init(
        api: any APIProtocol,
        types: [Components.Schemas.EventType]? = nil,
        retry: @escaping @Sendable (Int) -> Duration = { attempt in .seconds(min(30, 1 << min(attempt, 5))) }
    ) {
        self.api = api
        self.types = types
        self.retry = retry
    }

    public func elements() -> AsyncStream<Element> {
        let api = api
        let types = types
        let retry = retry
        return AsyncStream { continuation in
            let task = Task {
                var lastEventID: String?
                var attempt = 0
                while !Task.isCancelled {
                    do {
                        let output = try await api.streamEvents(query: .init(types: types), headers: .init(lastEventID: lastEventID))
                        guard case .ok(let ok) = output else { throw await APIError(output) }
                        continuation.yield(.connected)
                        attempt = 0
                        let decoder = JSONDecoder()
                        decoder.dateDecodingStrategy = .custom { decoder in
                            let text = try decoder.singleValueContainer().decode(String.self)
                            return try RFC3339DateTranscoder().decode(text)
                        }
                        let events = try ok.body.textEventStream.asDecodedServerSentEventsWithJSONData(
                            of: Components.Schemas.Event.self,
                            decoder: decoder
                        )
                        for try await message in events {
                            if let id = message.id { lastEventID = id }
                            if let event = message.data { continuation.yield(.event(event)) }
                        }
                        throw APIError(status: 0, problem: nil)
                    } catch is CancellationError {
                        break
                    } catch {
                        if Task.isCancelled { break }
                        attempt += 1
                        let delay = retry(attempt)
                        continuation.yield(.disconnected(error, retryIn: delay))
                        try? await Task.sleep(for: delay)
                    }
                }
                continuation.finish()
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }
}

extension Components.Schemas.Event {
    public var type: Components.Schemas.EventType {
        switch self {
        case .alert(let e): e.value1._type
        case .manifest_updated(let e): e.value1._type
        case .connectivity(let e): e.value1._type
        case .job_progress(let e): e.value1._type
        case .job_state(let e): e.value1._type
        case .lan_state(let e): e.value1._type
        case .stowPlan_stale(let e): e.value1._type
        case .stowPlan_updated(let e): e.value1._type
        case .queue_state(let e): e.value1._type
        case .seaworthy_updated(let e): e.value1._type
        case .resync(let e): e.value1._type
        case .service_state(let e): e.value1._type
        case .stores_removed(let e): e.value1._type
        case .stores_updated(let e): e.value1._type
        case .dock_changed(let e): e.value1._type
        }
    }
}
