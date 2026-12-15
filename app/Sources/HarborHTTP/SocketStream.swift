import Foundation
import Network
import Synchronization

public enum SocketError: Error, Equatable, Sendable, CustomStringConvertible {
    /// Nothing is listening at the path, or the caller may not open it.
    case unavailable(path: String, reason: String)
    case closed
    case timedOut

    public var description: String {
        switch self {
        case .unavailable(let path, let reason): "Can't connect to \(path): \(reason)"
        case .closed: "The connection closed early."
        case .timedOut: "The connection timed out."
        }
    }
}

/// A byte stream over a Unix domain socket, with async send and receive.
public final class SocketStream: Sendable {
    public let connection: NWConnection
    private let queue: DispatchQueue

    public init(connection: NWConnection) {
        self.connection = connection
        self.queue = DispatchQueue(label: "io.github.atiannicelli.snug-harbor.socket")
    }

    public convenience init(path: String) {
        self.init(connection: NWConnection(to: .unix(path: path), using: .tcp))
    }

    /// Starts the connection and waits until it is ready.
    public func open(timeout: Duration = .seconds(10)) async throws {
        let path: String
        if case .unix(let socketPath) = connection.endpoint { path = socketPath } else { path = "\(connection.endpoint)" }
        let resumed = Mutex(false)
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
                @Sendable @discardableResult func resume(_ result: Result<Void, any Error>) -> Bool {
                    let first = resumed.withLock { done in
                        defer { done = true }
                        return !done
                    }
                    if first { continuation.resume(with: result) }
                    return first
                }
                connection.stateUpdateHandler = { [connection] state in
                    switch state {
                    case .ready:
                        resume(.success(()))
                    case .waiting(let error), .failed(let error):
                        // Once open, a peer close must not cancel the connection: unread response bytes would be lost.
                        if resume(.failure(SocketError.unavailable(path: path, reason: error.localizedDescription))) {
                            connection.cancel()
                        }
                    case .cancelled:
                        resume(.failure(CancellationError()))
                    default:
                        break
                    }
                }
                connection.start(queue: queue)
                queue.asyncAfter(deadline: .now() + timeout.timeInterval) { [connection] in
                    let pending = resumed.withLock { !$0 }
                    if pending {
                        connection.cancel()
                        resume(.failure(SocketError.timedOut))
                    }
                }
            }
        } onCancel: {
            connection.cancel()
        }
    }

    public func send(_ bytes: some Collection<UInt8>) async throws {
        let data = Data(bytes)
        try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
            connection.send(content: data, completion: .contentProcessed { error in
                if let error { continuation.resume(throwing: error) } else { continuation.resume() }
            })
        }
    }

    /// Returns the next bytes, or `nil` once the peer has closed its side.
    public func receive() async throws -> Data? {
        try await withTaskCancellationHandler {
            try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Data?, any Error>) in
                connection.receive(minimumIncompleteLength: 1, maximumLength: 256 * 1024) { data, _, isComplete, error in
                    if let data, !data.isEmpty {
                        continuation.resume(returning: data)
                    } else if let error {
                        if case .posix(let code) = error, code == .ECANCELED {
                            continuation.resume(throwing: CancellationError())
                        } else {
                            continuation.resume(throwing: error)
                        }
                    } else if isComplete {
                        continuation.resume(returning: nil)
                    } else {
                        continuation.resume(returning: Data())
                    }
                }
            }
        } onCancel: {
            connection.cancel()
        }
    }

    public func close() {
        connection.cancel()
    }
}

extension Duration {
    var timeInterval: TimeInterval {
        let (seconds, attoseconds) = components
        return TimeInterval(seconds) + TimeInterval(attoseconds) / 1e18
    }
}
