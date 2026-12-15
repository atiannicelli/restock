import Foundation
import HarborAPI
import HarborHelperShared

/// The setup actions that need root, done by `harbor-helper` over XPC.
public protocol PrivilegedHelper: Sendable {
    /// Creates the `_harbor` account and harbord's state and log folders.
    func prepareService() async throws
    /// Creates `SnugHarbor/` on the volume harbord reports at `mountPoint`, owned by `_harbor`.
    func prepareVolume(mountPoint: String) async throws
    /// Applies a readiness checklist fix.
    func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws
    /// Installs Apple's `container` runtime from the installer package harbord stocked at `path`, after the helper
    /// checks its hash and Apple's signature.
    func installContainerRuntime(package path: String) async throws
}

public enum PrivilegedHelperError: LocalizedError, Equatable, Sendable {
    /// The helper couldn't be reached, or refused the connection.
    case unavailable(String)
    /// The helper ran the action and it failed.
    case failed(String)
    /// macOS blocked the helper from the drive until the user turns on Full Disk Access for Snug Harbor in System
    /// Settings › Privacy & Security. The message says which drive.
    case needsFullDiskAccess(String)
    /// macOS took the call but never started the helper.
    case noAnswer

    public var errorDescription: String? {
        switch self {
        case .unavailable:
            "Snug Harbor's setup helper isn't available. Check that Snug Harbor is allowed in System Settings › General › Login Items & Extensions, then try again."
        case .noAnswer:
            "Snug Harbor's setup helper didn't start. macOS sometimes won't start a background service that was just installed again until the Mac restarts. Restart this Mac, then open Snug Harbor and try again."
        case .failed(let message), .needsFullDiskAccess(let message):
            message
        }
    }

    /// Whether the user fixes it by turning on Full Disk Access for Snug Harbor.
    public var isFullDiskAccess: Bool {
        if case .needsFullDiskAccess = self { return true }
        return false
    }
}

/// Talks to `harbor-helper`, the root LaunchDaemon bundled in the app. The helper checks this app's code signature
/// before accepting the connection, and the app checks the helper's in return.
public final class XPCPrivilegedHelper: PrivilegedHelper, @unchecked Sendable {
    public typealias ConnectionFactory = @Sendable () -> NSXPCConnection

    let makeConnection: ConnectionFactory
    /// How long to wait for the helper's first answer before deciding macOS didn't start it.
    let startTimeout: TimeInterval

    public init(makeConnection: @escaping ConnectionFactory = XPCPrivilegedHelper.machService, startTimeout: TimeInterval = 20) {
        self.makeConnection = makeConnection
        self.startTimeout = startTimeout
    }

    /// The helper's Mach service, held to the helper's identifier and, in Developer ID builds, the app's own team.
    public static let machService: ConnectionFactory = {
        let connection = NSXPCConnection(machServiceName: HelperIdentity.machServiceName, options: .privileged)
        connection.setCodeSigningRequirement(CodeRequirement.helper(teamID: SigningInfo.currentTeamID()))
        return connection
    }

    public func version() async throws -> String {
        let connection = connect()
        defer { connection.invalidate() }
        return try await send(on: connection, timeout: startTimeout, Self.getVersion)
    }

    public func prepareService() async throws {
        try await call { helper, done in helper.prepareService { done(Self.result($0)) } }
    }

    public func prepareVolume(mountPoint: String) async throws {
        try await call { helper, done in helper.prepareVolume(atPath: mountPoint) { done(Self.result($0)) } }
    }

    public func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws {
        guard let setting = ReadinessSetting(rawValue: action.rawValue) else {
            throw PrivilegedHelperError.failed("Snug Harbor's setup helper can't apply \(action.rawValue).")
        }
        try await call { helper, done in helper.applySetting(setting.rawValue) { done(Self.result($0)) } }
    }

    public func installContainerRuntime(package path: String) async throws {
        try await call { helper, done in helper.installContainerRuntime(atPath: path) { done(Self.result($0)) } }
    }

    static func result(_ message: String?) -> Result<Void, any Error> {
        guard let message else { return .success(()) }
        if let rest = Self.strippingPrefix(HelperFailureCode.fullDiskAccess, from: message) {
            return .failure(PrivilegedHelperError.needsFullDiskAccess(rest))
        }
        return .failure(PrivilegedHelperError.failed(message))
    }

    /// The message without the helper's failure code, or nil when it carries a different code.
    static func strippingPrefix(_ prefix: String, from message: String) -> String? {
        message.hasPrefix(prefix) ? String(message.dropFirst(prefix.count)) : nil
    }

    private static func getVersion(_ helper: any HarborHelperProtocol, _ done: @escaping @Sendable (Result<String, any Error>) -> Void) {
        helper.getVersion { done(.success($0)) }
    }

    private func connect() -> NSXPCConnection {
        let connection = makeConnection()
        connection.remoteObjectInterface = HelperIdentity.interface()
        connection.resume()
        return connection
    }

    /// launchd can accept a call and never start the helper, so the first answer has a time limit; the action itself can
    /// take as long as it needs.
    private func call<Value: Sendable>(
        _ body: (any HarborHelperProtocol, @escaping @Sendable (Result<Value, any Error>) -> Void) -> Void
    ) async throws -> Value {
        let connection = connect()
        defer { connection.invalidate() }
        _ = try await send(on: connection, timeout: startTimeout, Self.getVersion)
        return try await send(on: connection, timeout: nil, body)
    }

    private func send<Value: Sendable>(
        on connection: NSXPCConnection, timeout: TimeInterval?,
        _ body: (any HarborHelperProtocol, @escaping @Sendable (Result<Value, any Error>) -> Void) -> Void
    ) async throws -> Value {
        try await withCheckedThrowingContinuation { continuation in
            let once = ResumeOnce(continuation)
            if let timeout {
                DispatchQueue.global().asyncAfter(deadline: .now() + timeout) { once.resume(.failure(PrivilegedHelperError.noAnswer)) }
            }
            let proxy = connection.remoteObjectProxyWithErrorHandler { error in
                once.resume(.failure(PrivilegedHelperError.unavailable(error.localizedDescription)))
            }
            guard let helper = proxy as? any HarborHelperProtocol else {
                once.resume(.failure(PrivilegedHelperError.unavailable("unexpected proxy")))
                return
            }
            body(helper) { once.resume($0) }
        }
    }
}

/// Resumes a continuation once, whichever of the reply and the connection error comes first.
private final class ResumeOnce<Value: Sendable>: @unchecked Sendable {
    private let lock = NSLock()
    private var continuation: CheckedContinuation<Value, any Error>?

    init(_ continuation: CheckedContinuation<Value, any Error>) {
        self.continuation = continuation
    }

    func resume(_ result: Result<Value, any Error>) {
        let continuation = lock.withLock {
            defer { self.continuation = nil }
            return self.continuation
        }
        continuation?.resume(with: result)
    }
}

/// Records each call and succeeds, or fails with `failure`. For tests, the mock and screenshots.
public final class FakePrivilegedHelper: PrivilegedHelper, @unchecked Sendable {
    public enum Call: Equatable, Sendable {
        case prepareService
        case prepareVolume(String)
        case apply(String)
        case installContainerRuntime(String)
    }

    private let lock = NSLock()
    private var _calls: [Call] = []
    private var _failure: String?
    private var _error: (any Error)?

    public init(failure: String? = nil, error: (any Error)? = nil) {
        _failure = failure
        _error = error
    }

    public var calls: [Call] { lock.withLock { _calls } }

    public var failure: String? {
        get { lock.withLock { _failure } }
        set { lock.withLock { _failure = newValue } }
    }

    /// Fails every call with this error instead of `failure`.
    public var error: (any Error)? {
        get { lock.withLock { _error } }
        set { lock.withLock { _error = newValue } }
    }

    public func prepareService() async throws {
        try record(.prepareService)
    }

    public func prepareVolume(mountPoint: String) async throws {
        try record(.prepareVolume(mountPoint))
    }

    public func apply(_ action: Schemas.ReadinessCheck.FixActionPayload) async throws {
        try record(.apply(action.rawValue))
    }

    public func installContainerRuntime(package path: String) async throws {
        try record(.installContainerRuntime(path))
    }

    private func record(_ call: Call) throws {
        let (failure, error) = lock.withLock {
            _calls.append(call)
            return (_failure, _error)
        }
        if let error { throw error }
        if let failure { throw PrivilegedHelperError.failed(failure) }
    }
}
