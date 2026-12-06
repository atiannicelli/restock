import Foundation
@testable import RestockHelperCore

/// Records every command and answers with `respond`, which by default succeeds with no output.
final class RecordingRunner: CommandRunner, @unchecked Sendable {
    private let lock = NSLock()
    private var _commands: [Command] = []
    let respond: @Sendable (Command) -> CommandOutput

    init(respond: @escaping @Sendable (Command) -> CommandOutput = { _ in .success }) {
        self.respond = respond
    }

    var commands: [Command] { lock.withLock { _commands } }
    /// The commands that change the system, as shell lines.
    var changes: [String] { commands.filter(\.changesSystem).map(\.description) }

    func run(_ command: Command) throws -> CommandOutput {
        lock.withLock { _commands.append(command) }
        return respond(command)
    }
}

/// Answers `dscl` reads for a Mac where `_restock` has the given IDs (nil when the record is missing) and the other
/// accounts use `takenUIDs` and `takenGIDs`.
func directory(
    uid: Int?, gid: Int?, userExists: Bool? = nil, groupExists: Bool? = nil,
    takenUIDs: [Int] = [0, 1, 441, 501], takenGIDs: [Int] = [0, 20, 80, 400, 441]
) -> @Sendable (Command) -> CommandOutput {
    let notFound = CommandOutput(status: 56, stderr: "<dscl_cmd> DS Error: -14136 (eDSRecordNotFound)")
    return { command in
        guard command.path == "/usr/bin/dscl" else { return .success }
        switch Array(command.arguments.dropFirst()) {
        case ["-read", "/Users/_restock", "UniqueID"]:
            if let uid { return CommandOutput(stdout: "UniqueID: \(uid)\n") }
            return userExists == true ? CommandOutput(stdout: "") : notFound
        case ["-read", "/Groups/_restock", "PrimaryGroupID"]:
            if let gid { return CommandOutput(stdout: "PrimaryGroupID: \(gid)\n") }
            return groupExists == true ? CommandOutput(stdout: "") : notFound
        case ["-list", "/Users", "UniqueID"]:
            return CommandOutput(stdout: takenUIDs.map { "user\($0)    \($0)\n" }.joined())
        case ["-list", "/Groups", "PrimaryGroupID"]:
            return CommandOutput(stdout: takenGIDs.map { "group\($0)    \($0)\n" }.joined())
        default:
            return .success
        }
    }
}

struct FakeProbe: SystemProbe {
    var mounts: [String: MountInfo] = [:]
    var items: [String: ItemInfo] = [:]

    func mount(at path: String) -> MountInfo? { mounts[path] }
    func item(at path: String) -> ItemInfo? { items[path] }
}

final class FakePeer: PeerConnection {
    let processIdentifier: pid_t
    let effectiveUserIdentifier: uid_t
    private(set) var requirement: String?

    init(pid: pid_t = 4242, uid: uid_t = 501) {
        processIdentifier = pid
        effectiveUserIdentifier = uid
    }

    func setCodeSigningRequirement(_ requirement: String) {
        self.requirement = requirement
    }
}

struct FakeSigning: CodeSigning {
    var teamID: String?
    var appHash: String?
    var admins: Set<uid_t> = [501]
    /// The requirement each pid satisfies.
    var satisfied: [pid_t: String] = [:]

    func ownTeamID() -> String? { teamID }
    func cdhash(at url: URL) -> String? { appHash }
    func process(_ pid: pid_t, satisfies requirement: String) -> Bool { satisfied[pid] == requirement }
    func isAdmin(_ uid: uid_t) -> Bool { admins.contains(uid) }
}

final class LogLines: @unchecked Sendable {
    private let lock = NSLock()
    private var _lines: [String] = []
    var lines: [String] { lock.withLock { _lines } }
    func append(_ line: String) { lock.withLock { _lines.append(line) } }
}
