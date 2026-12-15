import CryptoKit
import Foundation
import HarborHelperShared

/// Where the helper's actions write. The defaults match harbord's production paths.
public struct HelperPaths: Equatable, Sendable {
    public var stateDir = "/Library/Application Support/SnugHarbor"
    public var logDir = "/Library/Logs/SnugHarbor"
    /// `SnugHarbor/` for the startup volume, which harbord reports as mounted at `/`.
    public var internalRoot = "/Users/Shared/SnugHarbor"
    /// The writable half of the startup volume; `/` itself is the sealed system volume.
    public var dataVolume = "/System/Volumes/Data"
    /// The harbord binary the firewall rule is for.
    public var harbord: String

    /// Where harbord puts its admin socket.
    public var runDir: String { (stateDir as NSString).appendingPathComponent("run") }

    public init(harbord: String) {
        self.harbord = harbord
    }

    /// Paths for a helper running from `<App>.app/Contents/MacOS/`. Outside an app bundle (a development build), harbord
    /// is taken from `/Applications/SnugHarbor.app`.
    public static func forHelper(at executable: URL) -> HelperPaths {
        HelperPaths(harbord: (enclosingApp(of: executable) ?? URL(fileURLWithPath: "/Applications/SnugHarbor.app"))
            .appendingPathComponent("Contents/MacOS/harbord").path)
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
    public static let account = "_harbor"
    /// Members of this group may use harbord's admin socket; it matches harbord's default `--socket-group`.
    public static let socketGroup = "admin"
    static let idRange = 400...499

    let runner: any CommandRunner
    let probe: any SystemProbe
    /// The lowercase hex SHA-256 of a file.
    let sha256: @Sendable (String) throws -> String
    public let paths: HelperPaths
    private let lock = NSLock()

    public init(
        runner: any CommandRunner, probe: any SystemProbe = LiveSystemProbe(), paths: HelperPaths,
        sha256: @escaping @Sendable (String) throws -> String = HelperActions.fileSHA256
    ) {
        self.runner = runner
        self.probe = probe
        self.paths = paths
        self.sha256 = sha256
    }

    // MARK: Service account

    /// Creates the `_harbor` group and user if they're missing, then harbord's state and log folders owned by them.
    /// The state folder's `run/` belongs to the socket group: harbord isn't a member, so it can't give its admin socket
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
            try runner.runChecked(dscl(["-create", group, "RealName", "Snug Harbor service"], changes: true))
            try runner.runChecked(dscl(["-create", group, "Password", "*"], changes: true))
        }
        let user = "/Users/\(Self.account)"
        if account.uid == nil {
            if !account.userExists { try runner.runChecked(dscl(["-create", user], changes: true)) }
            for (key, value) in [
                ("UniqueID", String(id)), ("PrimaryGroupID", String(gid)), ("RealName", "Snug Harbor service"),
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

    /// Prepares `SnugHarbor/` on the volume harbord reports at `mountPoint`: `/` for the startup volume, or `/Volumes/<name>`.
    public func prepareVolume(mountPoint: String) throws {
        try lock.withLock {
            let (root, volume) = try Self.harborRoot(for: mountPoint, paths: paths)
            guard let mount = probe.mount(at: volume), mount.mountedOn == volume else {
                throw HelperError.notMounted(mountPoint)
            }
            guard mount.isLocal else { throw HelperError.notLocal(mountPoint) }
            guard !mount.isReadOnly else { throw HelperError.readOnly(mountPoint) }
            guard ["apfs", "hfs"].contains(mount.fileSystem) else {
                throw HelperError.unsupportedFileSystem(mountPoint, mount.fileSystem)
            }
            if mount.ignoresOwnership {
                try runChecked(Command("/usr/sbin/diskutil", ["enableOwnership", volume]), on: volume)
            }

            let staging = root + "/staging"
            let marker = staging + "/.metadata_never_index"
            let existing = try requireDirectoryOrMissing(root)
            _ = try requireDirectoryOrMissing(staging)
            let account = try readAccount()
            // A dry run may be previewing prepare-service too, so it carries on as if the account were new.
            guard account.uid != nil || runner is DryRunRunner else { throw HelperError.serviceUserMissing }
            let owner = "\(Self.account):\(Self.account)"

            try runChecked(Command("/bin/mkdir", ["-p", staging]), on: volume)
            // A drive from another Mac can hold files owned by a different _harbor uid; take them all over.
            if let existing, existing.owner == account.uid.map({ uid_t($0) }) {
                try runChecked(Command("/usr/sbin/chown", ["-h", owner, root, staging]), on: volume)
            } else {
                try runChecked(Command("/usr/sbin/chown", ["-R", owner, root]), on: volume)
            }
            try runChecked(Command("/bin/chmod", ["-h", "0755", root, staging]), on: volume)

            switch probe.item(at: marker)?.kind {
            case nil: try runChecked(Command("/usr/bin/touch", [marker]), on: volume)
            case .file: break
            default: throw HelperError.notDirectory(marker)
            }
            try runChecked(Command("/usr/sbin/chown", ["-h", owner, marker]), on: volume)
            // Best effort: some volumes don't support Time Machine exclusions, and that shouldn't block adoption.
            _ = try runner.run(Command("/usr/bin/tmutil", ["addexclusion", staging]))
        }
    }

    /// Runs a command that writes to the drive at `volume`. macOS blocks a root daemon from creating anything on an
    /// external drive until the user turns on Full Disk Access for Snug Harbor, and every write then fails with "Operation
    /// not permitted", so name the setting instead of the command.
    @discardableResult
    private func runChecked(_ command: Command, on volume: String) throws -> CommandOutput {
        do {
            return try runner.runChecked(command)
        } catch let error as HelperError {
            if case .commandFailed(_, let output) = error,
               output.stderr.localizedCaseInsensitiveContains("Operation not permitted") {
                throw HelperError.fullDiskAccessRequired(volume)
            }
            throw error
        }
    }

    /// `SnugHarbor/` for a mount point, and the path to check the mount at.
    static func harborRoot(for mountPoint: String, paths: HelperPaths) throws -> (root: String, volume: String) {
        var path = mountPoint
        while path.count > 1, path.hasSuffix("/") { path.removeLast() }
        guard path.hasPrefix("/") else { throw HelperError.invalidMountPoint(mountPoint) }
        if path == "/" || path == paths.dataVolume { return (paths.internalRoot, paths.dataVolume) }
        let parts = path.split(separator: "/", omittingEmptySubsequences: false).dropFirst()
        guard parts.count == 2, parts.first == "Volumes", let name = parts.last,
              !name.isEmpty, name != ".", name != ".."
        else { throw HelperError.invalidMountPoint(mountPoint) }
        return (path + "/SnugHarbor", path)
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

    // MARK: Container runtime

    /// Apple's team for the `container` installer, whose certificate reads "Developer ID Installer: Apple Inc. -
    /// Containerization (UPBK2H6LZM)".
    public static let containerTeamID = "UPBK2H6LZM"
    /// The `container` installer packages Snug Harbor has tested, by SHA-256: the `runtime-container` catalog item's pinned
    /// checksums. A package with any other hash is refused even when Apple signed it, so a caller can't downgrade the
    /// runtime to an untested release.
    public static let containerPackages: [String: String] = [
        "b6739caf3d47ca53a78f1a7edf32521420a75c7941838c3cefa75f30b80f5a97": "1.7.1",
    ]

    /// Installs Apple's `container` runtime from the installer package harbord stocked at `path`. The package is
    /// copied somewhere only root can write first, so it can't change between the checks and the install; then its
    /// hash must be one of `containerPackages` and its signature Apple's Containerization installer certificate.
    /// Returns the version installed. harbord stops Photos before the app asks for this.
    @discardableResult
    public func installContainerRuntime(package path: String) throws -> String {
        try lock.withLock {
            guard path.hasPrefix("/"), path.hasSuffix(".pkg") else { throw HelperError.untrustedPackage(path, "not a .pkg path") }
            switch probe.item(at: path)?.kind {
            case .file: break
            case .symlink: throw HelperError.symlink(path)
            case nil: throw HelperError.untrustedPackage(path, "it doesn't exist")
            default: throw HelperError.notDirectory(path)
            }
            let dryRun = runner is DryRunRunner
            var dir = try runner.runChecked(Command("/usr/bin/mktemp", ["-d", "/private/tmp/harbor-container.XXXXXX"]))
                .stdout.trimmingCharacters(in: .whitespacesAndNewlines)
            if dir.isEmpty { dir = "/private/tmp/harbor-container.XXXXXX" }
            defer { _ = try? runner.run(Command("/bin/rm", ["-rf", dir])) }
            let copy = dir + "/container.pkg"
            try runner.runChecked(Command("/bin/cp", [path, copy]))
            // A dry run made no copy, so it checks the original.
            let checked = dryRun ? path : copy
            let hash = try sha256(checked)
            guard let version = Self.containerPackages[hash] else {
                throw HelperError.untrustedPackage(path, "its SHA-256 \(hash) isn't a container release Snug Harbor has tested")
            }
            let signature = try runner.run(Command("/usr/sbin/pkgutil", ["--check-signature", checked], changesSystem: false))
            guard signature.status == 0, Self.signedByApple(signature.stdout) else {
                throw HelperError.untrustedPackage(path, "it isn't signed by Apple's Containerization installer certificate")
            }
            try runner.runChecked(Command("/usr/sbin/installer", ["-pkg", copy, "-target", "/"]))
            return version
        }
    }

    /// Whether `pkgutil --check-signature` output shows a Developer ID package whose leaf certificate is Apple's, team
    /// `containerTeamID`.
    static func signedByApple(_ output: String) -> Bool {
        let lines = output.split(separator: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
        guard lines.contains("Status: signed by a developer certificate issued by Apple for distribution") else { return false }
        guard let leaf = lines.first(where: { $0.hasPrefix("1. ") }) else { return false }
        return leaf.hasPrefix("1. Developer ID Installer: Apple Inc.") && leaf.hasSuffix("(\(containerTeamID))")
    }

    @Sendable public static func fileSHA256(_ path: String) throws -> String {
        guard let handle = FileHandle(forReadingAtPath: path) else {
            throw HelperError.untrustedPackage(path, "it can't be read")
        }
        defer { try? handle.close() }
        var hasher = SHA256()
        while let chunk = try handle.read(upToCount: 1 << 20), !chunk.isEmpty {
            hasher.update(data: chunk)
        }
        return hasher.finalize().map { String(format: "%02x", $0) }.joined()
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
            guard probe.item(at: paths.harbord)?.kind == .file else { throw HelperError.harbordMissing(paths.harbord) }
            let firewall = "/usr/libexec/ApplicationFirewall/socketfilterfw"
            return [Command(firewall, ["--add", paths.harbord]), Command(firewall, ["--unblockapp", paths.harbord])]
        }
    }
}
