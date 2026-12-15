import Darwin
import Foundation

public struct MountInfo: Equatable, Sendable {
    /// Where the file system containing the path is mounted.
    public var mountedOn: String
    public var fileSystem: String
    public var isLocal: Bool
    public var isReadOnly: Bool
    /// "Ignore ownership on this volume" is on.
    public var ignoresOwnership: Bool

    public init(mountedOn: String, fileSystem: String, isLocal: Bool = true, isReadOnly: Bool = false, ignoresOwnership: Bool = false) {
        self.mountedOn = mountedOn
        self.fileSystem = fileSystem
        self.isLocal = isLocal
        self.isReadOnly = isReadOnly
        self.ignoresOwnership = ignoresOwnership
    }
}

public struct ItemInfo: Equatable, Sendable {
    public enum Kind: Sendable { case directory, symlink, file, other }
    public var kind: Kind
    public var owner: uid_t

    public init(kind: Kind, owner: uid_t) {
        self.kind = kind
        self.owner = owner
    }
}

/// The file system queries the helper makes without running a command, injectable for tests.
public protocol SystemProbe: Sendable {
    /// The mount containing `path`, following symlinks.
    func mount(at path: String) -> MountInfo?
    /// The item at `path` itself, not following a symlink; nil when nothing is there.
    func item(at path: String) -> ItemInfo?
}

public struct LiveSystemProbe: SystemProbe {
    public init() {}

    public func mount(at path: String) -> MountInfo? {
        var info = statfs()
        guard statfs(path, &info) == 0 else { return nil }
        let flags = Int32(bitPattern: info.f_flags)
        return MountInfo(
            mountedOn: Self.string(&info.f_mntonname),
            fileSystem: Self.string(&info.f_fstypename),
            isLocal: flags & MNT_LOCAL != 0,
            isReadOnly: flags & MNT_RDONLY != 0,
            ignoresOwnership: flags & MNT_UNKNOWNPERMISSIONS != 0
        )
    }

    public func item(at path: String) -> ItemInfo? {
        var info = stat()
        guard lstat(path, &info) == 0 else { return nil }
        let kind: ItemInfo.Kind = switch info.st_mode & S_IFMT {
        case S_IFDIR: .directory
        case S_IFLNK: .symlink
        case S_IFREG: .file
        default: .other
        }
        return ItemInfo(kind: kind, owner: info.st_uid)
    }

    private static func string<T>(_ tuple: inout T) -> String {
        withUnsafeBytes(of: &tuple) { raw in
            String(decoding: raw.prefix { $0 != 0 }, as: UTF8.self)
        }
    }
}
