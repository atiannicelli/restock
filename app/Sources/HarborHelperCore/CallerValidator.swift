import Darwin
import Foundation
import os
import HarborHelperShared
import Security

/// The parts of an incoming XPC connection the validator looks at.
public protocol PeerConnection: AnyObject {
    var processIdentifier: pid_t { get }
    var effectiveUserIdentifier: uid_t { get }
    func setCodeSigningRequirement(_ requirement: String)
}

extension NSXPCConnection: PeerConnection {}

/// Code signing and group checks, injectable for tests.
public protocol CodeSigning: Sendable {
    /// The helper's own team ID; nil when it's signed ad-hoc.
    func ownTeamID() -> String?
    /// The cdhash of the code at `url` as hex; nil when it isn't signed.
    func cdhash(at url: URL) -> String?
    /// Whether the running process `pid` satisfies the code requirement `requirement`.
    func process(_ pid: pid_t, satisfies requirement: String) -> Bool
    func isAdmin(_ uid: uid_t) -> Bool
}

public struct SystemCodeSigning: CodeSigning {
    public init() {}

    public func ownTeamID() -> String? {
        SigningInfo.currentTeamID()
    }

    public func cdhash(at url: URL) -> String? {
        SigningInfo.cdhash(at: url)
    }

    public func process(_ pid: pid_t, satisfies requirement: String) -> Bool {
        var code: SecCode?
        let attributes = [kSecGuestAttributePid: pid] as CFDictionary
        guard SecCodeCopyGuestWithAttributes(nil, attributes, [], &code) == errSecSuccess, let code else { return false }
        var compiled: SecRequirement?
        guard SecRequirementCreateWithString(requirement as CFString, [], &compiled) == errSecSuccess, let compiled else {
            return false
        }
        return SecCodeCheckValidity(code, [], compiled) == errSecSuccess
    }

    public func isAdmin(_ uid: uid_t) -> Bool {
        var entry = passwd()
        var result: UnsafeMutablePointer<passwd>?
        var buffer = [CChar](repeating: 0, count: 4096)
        guard getpwuid_r(uid, &entry, &buffer, buffer.count, &result) == 0, result != nil, let name = entry.pw_name else {
            return false
        }
        var count: Int32 = 64
        while count <= 4096 {
            var groups = [Int32](repeating: 0, count: Int(count))
            if getgrouplist(name, Int32(bitPattern: entry.pw_gid), &groups, &count) != -1 {
                return groups.prefix(Int(count)).contains(80)
            }
            count *= 2
        }
        return false
    }
}

/// Accepts a connection only from an admin user running SnugHarbor.app, signed by the helper's own team (or, for ad-hoc
/// local builds, the exact app bundle the helper ships in). The requirement is also set on the connection, so the OS
/// checks every message and a reused pid can't slip in after this check.
public struct CallerValidator: Sendable {
    let signing: any CodeSigning
    /// The app bundle the helper ships in.
    let app: URL?
    let log: @Sendable (String) -> Void

    public init(signing: any CodeSigning = SystemCodeSigning(), app: URL?, log: @escaping @Sendable (String) -> Void = CallerValidator.logRejection) {
        self.signing = signing
        self.app = app
        self.log = log
    }

    public func requirement() -> String? {
        CodeRequirement.app(teamID: signing.ownTeamID(), adhocCDHash: app.flatMap(signing.cdhash(at:)))
    }

    public func accept(_ peer: any PeerConnection) -> Bool {
        let pid = peer.processIdentifier
        guard signing.isAdmin(peer.effectiveUserIdentifier) else {
            log("rejected pid \(pid): uid \(peer.effectiveUserIdentifier) isn't an admin")
            return false
        }
        guard let requirement = requirement() else {
            log("rejected pid \(pid): the helper isn't inside a signed SnugHarbor.app, so there's no app to trust")
            return false
        }
        guard signing.process(pid, satisfies: requirement) else {
            log("rejected pid \(pid): it doesn't satisfy \(requirement)")
            return false
        }
        peer.setCodeSigningRequirement(requirement)
        return true
    }

    public static let logger = Logger(subsystem: HelperIdentity.logSubsystem, category: "xpc")

    public static let logRejection: @Sendable (String) -> Void = { message in
        logger.error("\(message, privacy: .public)")
    }
}
