import Foundation
import os
import RestockHelperShared

/// The object the helper exports over XPC. Each call runs its action and replies with nil or an error message.
public final class HelperService: NSObject, RestockHelperProtocol, @unchecked Sendable {
    let actions: HelperActions
    let version: String
    let activity: Activity?
    static let logger = Logger(subsystem: HelperIdentity.logSubsystem, category: "actions")

    public init(actions: HelperActions, version: String, activity: Activity? = nil) {
        self.actions = actions
        self.version = version
        self.activity = activity
    }

    public func getVersion(withReply reply: @escaping @Sendable (String) -> Void) {
        reply(version)
    }

    public func prepareService(withReply reply: @escaping @Sendable (String?) -> Void) {
        reply(perform("prepare-service") { try actions.prepareService() })
    }

    public func prepareVolume(atPath path: String, withReply reply: @escaping @Sendable (String?) -> Void) {
        reply(perform("adopt-volume \(path)") { try actions.prepareVolume(mountPoint: path) })
    }

    public func applySetting(_ setting: String, withReply reply: @escaping @Sendable (String?) -> Void) {
        guard let parsed = ReadinessSetting(rawValue: setting) else {
            reply(HelperError.unsupportedSetting(setting).localizedDescription)
            return
        }
        reply(perform("apply \(setting)") { try actions.apply(parsed) })
    }

    public func installContainerRuntime(atPath path: String, withReply reply: @escaping @Sendable (String?) -> Void) {
        reply(perform("install-container-runtime \(path)") { try actions.installContainerRuntime(package: path) })
    }

    private func perform(_ name: String, _ action: () throws -> Void) -> String? {
        activity?.begin()
        defer { activity?.end() }
        do {
            try action()
            Self.logger.notice("\(name, privacy: .public): done")
            return nil
        } catch {
            let message = (error as? HelperError)?.wireMessage ?? error.localizedDescription
            Self.logger.error("\(name, privacy: .public): \(message, privacy: .public)")
            return message
        }
    }
}

/// Accepts the connections `validate` allows and hands them the helper service.
public final class HelperListenerDelegate: NSObject, NSXPCListenerDelegate, @unchecked Sendable {
    let service: HelperService
    let validate: @Sendable (NSXPCConnection) -> Bool
    let activity: Activity?

    public init(service: HelperService, activity: Activity? = nil, validate: @escaping @Sendable (NSXPCConnection) -> Bool) {
        self.service = service
        self.activity = activity
        self.validate = validate
    }

    public func listener(_ listener: NSXPCListener, shouldAcceptNewConnection connection: NSXPCConnection) -> Bool {
        guard validate(connection) else { return false }
        connection.exportedInterface = HelperIdentity.interface()
        connection.exportedObject = service
        if let activity {
            activity.begin()
            connection.invalidationHandler = { activity.end() }
        }
        connection.resume()
        return true
    }
}

/// Counts open connections and running actions, so the helper can exit once it has been idle for a while; launchd
/// starts it again on the next call, from the app bundle that's installed then.
public final class Activity: @unchecked Sendable {
    private let lock = NSLock()
    private var active = 0
    private var idleSince: Date
    private let now: @Sendable () -> Date

    public init(now: @escaping @Sendable () -> Date = Date.init) {
        self.now = now
        idleSince = now()
    }

    public func begin() {
        lock.withLock { active += 1 }
    }

    public func end() {
        lock.withLock {
            active = max(0, active - 1)
            if active == 0 { idleSince = now() }
        }
    }

    public func isIdle(for interval: TimeInterval) -> Bool {
        lock.withLock { active == 0 && now().timeIntervalSince(idleSince) >= interval }
    }
}
