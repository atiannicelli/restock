import Foundation

/// A system command the helper runs. `changesSystem` is false for read-only queries, which dry runs still execute.
public struct Command: Equatable, Sendable, CustomStringConvertible {
    public var path: String
    public var arguments: [String]
    public var changesSystem: Bool

    public init(_ path: String, _ arguments: [String], changesSystem: Bool = true) {
        self.path = path
        self.arguments = arguments
        self.changesSystem = changesSystem
    }

    /// The command as you'd type it in a shell.
    public var description: String {
        ([path] + arguments).map(Self.quote).joined(separator: " ")
    }

    static func quote(_ word: String) -> String {
        let safe = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./:=,@%+")
        if !word.isEmpty, word.unicodeScalars.allSatisfy(safe.contains) { return word }
        return "'" + word.replacingOccurrences(of: "'", with: "'\\''") + "'"
    }
}

public struct CommandOutput: Equatable, Sendable {
    public var status: Int32
    public var stdout: String
    public var stderr: String

    public init(status: Int32 = 0, stdout: String = "", stderr: String = "") {
        self.status = status
        self.stdout = stdout
        self.stderr = stderr
    }

    public static let success = CommandOutput()
}

/// Runs system commands. A non-zero exit is returned, not thrown; `runChecked` throws on one.
public protocol CommandRunner: Sendable {
    func run(_ command: Command) throws -> CommandOutput
}

extension CommandRunner {
    @discardableResult
    public func runChecked(_ command: Command) throws -> CommandOutput {
        let output = try run(command)
        guard output.status == 0 else { throw HelperError.commandFailed(command.description, output) }
        return output
    }
}

/// Runs commands with `Process`, with a fixed `PATH` and nothing else inherited from the environment.
public struct SystemCommandRunner: CommandRunner {
    public init() {}

    public func run(_ command: Command) throws -> CommandOutput {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: command.path)
        process.arguments = command.arguments
        process.environment = ["PATH": "/usr/bin:/bin:/usr/sbin:/sbin", "LANG": "C"]
        process.currentDirectoryURL = URL(fileURLWithPath: "/")
        process.standardInput = FileHandle.nullDevice
        let out = Pipe()
        let err = Pipe()
        process.standardOutput = out
        process.standardError = err
        try process.run()
        // Read both pipes concurrently so a chatty command can't fill one and block.
        let errData = LockedBox(Data())
        let group = DispatchGroup()
        DispatchQueue.global().async(group: group) {
            errData.value = err.fileHandleForReading.readDataToEndOfFile()
        }
        let outData = out.fileHandleForReading.readDataToEndOfFile()
        group.wait()
        process.waitUntilExit()
        return CommandOutput(
            status: process.terminationStatus,
            stdout: String(decoding: outData, as: UTF8.self),
            stderr: String(decoding: errData.value, as: UTF8.self)
        )
    }
}

/// Prints each command. Read-only commands still run through `inner` so later steps see the real system; commands
/// that change it are only printed.
public struct DryRunRunner: CommandRunner {
    let inner: any CommandRunner
    let print: @Sendable (String) -> Void

    public init(inner: any CommandRunner = SystemCommandRunner(), print: @escaping @Sendable (String) -> Void = { Swift.print($0) }) {
        self.inner = inner
        self.print = print
    }

    public func run(_ command: Command) throws -> CommandOutput {
        guard command.changesSystem else {
            print("# \(command)")
            return try inner.run(command)
        }
        print(command.description)
        return .success
    }
}

final class LockedBox<Value>: @unchecked Sendable {
    private let lock = NSLock()
    private var _value: Value

    init(_ value: Value) { _value = value }

    var value: Value {
        get { lock.withLock { _value } }
        set { lock.withLock { _value = newValue } }
    }
}
