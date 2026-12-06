import Foundation
import RestockHelperShared

/// Where the helper's actions write. The defaults match restockd's production paths.
public struct HelperPaths: Equatable, Sendable {
    public var stateDir = "/Library/Application Support/Restock"
    public var logDir = "/Library/Logs/Restock"
    /// `Restock/` for the startup volume, which restockd reports as mounted at `/`.
    public var internalRoot = "/Users/Shared/Restock"
    /// The writable half of the startup volume; `/` itself is the sealed system volume.
    public var dataVolume = "/System/Volumes/Data"
    /// The restockd binary the firewall rule is for.
    public var restockd: String

    /// Where restockd puts its admin socket.
    public var runDir: String { (stateDir as NSString).appendingPathComponent("run") }

    public init(restockd: String) {
        self.restockd = restockd
    }

    /// Paths for a helper running from `<App>.app/Contents/MacOS/`. Outside an app bundle (a development build), restockd
    /// is taken from `/Applications/Restock.app`.
    public static func forHelper(at executable: URL) -> HelperPaths {
        HelperPaths(restockd: (enclosingApp(of: executable) ?? URL(fileURLWithPath: "/Applications/Restock.app"))
            .appendingPathComponent("Contents/MacOS/restockd").path)
    }

    /// The `.app` bundle whose `Contents/MacOS/` holds `executable`.
    public static func enclosingApp(of executable: URL) -> URL? {
        let macOS = executable.deletingLastPathComponent()
        let contents = macOS.deletingLastPathComponent()
        let app = contents.deletingLastPathComponent()
        guard macOS.lastPathComponent == "MacOS", contents.lastPathComponent == "Contents", app.pathExtension == "app"
        else { return nil }
        return app
    }
}

/// The privileged actions. Every change to the system goes through `runner`, so tests and dry runs see each command.
public final class HelperActions: @unchecked Sendable {
    public static let account = "_restock"
    /// Members of this group may use restockd's admin socket; it matches restockd's default `--socket-group`.
    public static let socketGroup = "admin"
    static let idRange = 400...499

    let runner: any CommandRunner
    let probe: any SystemProbe
    public let paths: HelperPaths
    private let lock = NSLock()

    public init(runner: any CommandRunner, probe: any SystemProbe = LiveSystemProbe(), paths: HelperPaths) {
        self.runner = runner
        self.probe = probe
        self.paths = paths
    }

    // MARK: Service account

    /// Creates the `_restock` group and user if they're missing, then restockd's state and log folders owned by them.
    /// The state folder's `run/` belongs to the socket group: restockd isn't a member, so it can't give its admin socket
    /// that group itself, and a new socket takes its folder's group.
    public func prepareService() throws {
        try lock.withLock {
            try ensureServiceAccount()
            for dir in [paths.stateDir, paths.logDir] {
                try requireNotSymlink(dir)
                try runner.runChecked(Command("/bin/mkdir", ["-p", dir]))
                try runner.runChecked(Command("/usr/sbin/chown", ["-R", "\(Self.account):\(Self.account)", dir]))
                try runner.runChecked(Command("/bin/chmod", ["-h", "0755", dir]))
            }
            let run = paths.runDir
            try requireNotSymlink(run)
            try runner.runChecked(Command("/bin/mkdir", ["-p", run]))
            try runner.runChecked(Command("/usr/sbin/chown", ["-R", "\(Self.account):\(Self.socketGroup)", run]))
            try runner.runChecked(Command("/bin/chmod", ["-h", "0750", run]))
        }
    }

    struct Account: Equatable {
        var uid: Int?
        var userExists = false
        var gid: Int?
        var groupExists = false
    }

    func readAccount() throws -> Account {
        var account = Account()
        let user = try runner.run(dscl(["-read", "/Users/\(Self.account)", "UniqueID"]))
        if user.status == 0 {
            account.userExists = true
            account.uid = Self.attributes(user.stdout)["UniqueID"].flatMap { Int($0) }
        }
        let group = try runner.run(dscl(["-read", "/Groups/\(Self.account)", "PrimaryGroupID"]))
        if group.status == 0 {
            account.groupExists = true
            account.gid = Self.attributes(group.stdout)["PrimaryGroupID"].flatMap { Int($0) }
        }
        return account
    }

    private func ensureServiceAccount() throws {
        let account = try readAccount()
        if account.uid != nil, account.gid != nil { return }
        let usedUIDs = try usedIDs(["-list", "/Users", "UniqueID"])
        let usedGIDs = try usedIDs(["-list", "/Groups", "PrimaryGroupID"])
        // Keep whichever half exists, and give the new half the same number when it's free.
        let gid = try account.gid ?? Self.pickID(preferring: account.uid, unusedIn: usedGIDs, and: account.uid == nil ? usedUIDs : [])
        let id = try account.uid ?? Self.pickID(preferring: gid, unusedIn: usedUIDs, and: [])
        let group = "/Groups/\(Self.account)"
        if account.gid == nil {
            if !account.groupExists { try runner.runChecked(dscl(["-create", group], changes: true)) }
            try runner.runChecked(dscl(["-create", group, "PrimaryGroupID", String(gid)], changes: true))
            try runner.runChecked(dscl(["-create", group, "RealName", "Restock service"], changes: true))
            try runner.runChecked(dscl(["-create", group, "Password", "*"], changes: true))
        }
        let user = "/Users/\(Self.account)"
        if account.uid == nil {
            if !account.userExists { try runner.runChecked(dscl(["-create", user], changes: true)) }
            for (key, value) in [
                ("UniqueID", String(id)), ("PrimaryGroupID", String(gid)), ("RealName", "Restock service"),
                ("NFSHomeDirectory", "/var/empty"), ("UserShell", "/usr/bin/false"), ("Password", "*"), ("IsHidden", "1"),
            ] {
                try runner.runChecked(dscl(["-create", user, key, value], changes: true))
            }
        }
    }

    static func pickID(preferring preferred: Int?, unusedIn used: Set<Int>, and alsoUsed: Set<Int>) throws -> Int {
        if let preferred, !used.contains(preferred) { return preferred }
        guard let free = idRange.first(where: { !used.contains($0) && !alsoUsed.contains($0) }) else {
            throw HelperError.noFreeID
        }
        return free
    }

    private func usedIDs(_ arguments: [String]) throws -> Set<Int> {
        let output = try runner.runChecked(dscl(arguments))
        return Set(output.stdout.split(separator: "\n").compactMap { $0.split(separator: " ").last.flatMap { Int($0) } })
    }

    private func dscl(_ arguments: [String], changes: Bool = false) -> Command {
        Command("/usr/bin/dscl", ["."] + arguments, changesSystem: changes)
    }

    /// `Key: value` lines from `dscl -read`.
    static func attributes(_ output: String) -> [String: String] {
        var result: [String: String] = [:]
        for line in output.split(separator: "\n") {
            guard let colon = line.firstIndex(of: ":") else { continue }
            let value = line[line.index(after: colon)...].trimmingCharacters(in: .whitespaces)
            if !value.isEmpty { result[String(line[..<colon])] = value }
        }
        return result
    }

    // MARK: Volumes

    /// Prepares `Restock/` on the volume restockd reports at `mountPoint`: `/` for the startup volume, or `/Volumes/<name>`.
    public func prepareVolume(mountPoint: String) throws {
        try lock.withLock {
            let (root, volume) = try Self.restockRoot(for: mountPoint, paths: paths)
            guard let mount = probe.mount(at: volume), mount.mountedOn == volume else {
                throw HelperError.notMounted(mountPoint)
            }
            guard mount.isLocal else { throw HelperError.notLocal(mountPoint) }
            guard !mount.isReadOnly else { throw HelperError.readOnly(mountPoint) }
            guard ["apfs", "hfs"].contains(mount.fileSystem) else {
                throw HelperError.unsupportedFileSystem(mountPoint, mount.fileSystem)
            }
            if mount.ignoresOwnership {
                try runner.runChecked(Command("/usr/sbin/diskutil", ["enableOwnership", volume]))
            }

            let staging = root + "/staging"
            let marker = staging + "/.metadata_never_index"
            let existing = try requireDirectoryOrMissing(root)
            _ = try requireDirectoryOrMissing(staging)
            let account = try readAccount()
            // A dry run may be previewing prepare-service too, so it carries on as if the account were new.
            guard account.uid != nil || runner is DryRunRunner else { throw HelperError.serviceUserMissing }
            let owner = "\(Self.account):\(Self.account)"

            try runner.runChecked(Command("/bin/mkdir", ["-p", staging]))
            // A drive from another Mac can hold files owned by a different _restock uid; take them all over.
            if let existing, existing.owner == account.uid.map({ uid_t($0) }) {
                try runner.runChecked(Command("/usr/sbin/chown", ["-h", owner, root, staging]))
            } else {
                try runner.runChecked(Command("/usr/sbin/chown", ["-R", owner, root]))
            }
            try runner.runChecked(Command("/bin/chmod", ["-h", "0755", root, staging]))

            switch probe.item(at: marker)?.kind {
            case nil: try runner.runChecked(Command("/usr/bin/touch", [marker]))
            case .file: break
            default: throw HelperError.notDirectory(marker)
            }
            try runner.runChecked(Command("/usr/sbin/chown", ["-h", owner, marker]))
            // Best effort: some volumes don't support Time Machine exclusions, and that shouldn't block adoption.
            _ = try runner.run(Command("/usr/bin/tmutil", ["addexclusion", staging]))
        }
    }

    /// `Restock/` for a mount point, and the path to check the mount at.
    static func restockRoot(for mountPoint: String, paths: HelperPaths) throws -> (root: String, volume: String) {
        var path = mountPoint
        while path.count > 1, path.hasSuffix("/") { path.removeLast() }
        guard path.hasPrefix("/") else { throw HelperError.invalidMountPoint(mountPoint) }
        if path == "/" || path == paths.dataVolume { return (paths.internalRoot, paths.dataVolume) }
        let parts = path.split(separator: "/", omittingEmptySubsequences: false).dropFirst()
        guard parts.count == 2, parts.first == "Volumes", let name = parts.last,
              !name.isEmpty, name != ".", name != ".."
        else { throw HelperError.invalidMountPoint(mountPoint) }
        return (path + "/Restock", path)
    }

    private func requireNotSymlink(_ path: String) throws {
        if probe.item(at: path)?.kind == .symlink { throw HelperError.symlink(path) }
    }

    private func requireDirectoryOrMissing(_ path: String) throws -> ItemInfo? {
        guard let item = probe.item(at: path) else { return nil }
        switch item.kind {
        case .directory: return item
        case .symlink: throw HelperError.symlink(path)
        case .file, .other: throw HelperError.notDirectory(path)
        }
    }

    // MARK: Readiness settings

    public func apply(_ setting: ReadinessSetting) throws {
        try lock.withLock {
            for command in try commands(for: setting) { try runner.runChecked(command) }
        }
    }

    func commands(for setting: ReadinessSetting) throws -> [Command] {
        switch setting {
        case .autorestart:
            return [Command("/usr/bin/pmset", ["-a", "autorestart", "1"])]
        case .noSleep:
            return [Command("/usr/bin/pmset", ["-a", "sleep", "0", "disksleep", "0", "womp", "1"])]
        case .automount:
            return [Command("/usr/bin/defaults", [
                "write", "/Library/Preferences/SystemConfiguration/autodiskmount",
                "AutomountDisksWithoutUserLogin", "-bool", "true",
            ])]
        case .upsHalt:
            return [Command("/usr/bin/pmset", ["-u", "haltlevel", "20", "haltremain", "10"])]
        case .firewallAllow:
            guard probe.item(at: paths.restockd)?.kind == .file else { throw HelperError.restockdMissing(paths.restockd) }
            let firewall = "/usr/libexec/ApplicationFirewall/socketfilterfw"
            return [Command(firewall, ["--add", paths.restockd]), Command(firewall, ["--unblockapp", paths.restockd])]
        }
    }
}
