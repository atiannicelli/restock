import Foundation

/// What launchd says about a job in the system domain.
public struct LaunchdJob: Equatable, Sendable {
    /// launchd's word for it, such as "running" or "spawn scheduled".
    public var state: String?
    /// How many times launchd has tried to start it.
    public var runs: Int?
    public var pid: Int?
    /// nil until it has exited once.
    public var lastExitCode: Int?

    public init(state: String? = nil, runs: Int? = nil, pid: Int? = nil, lastExitCode: Int? = nil) {
        self.state = state
        self.runs = runs
        self.pid = pid
        self.lastExitCode = lastExitCode
    }

    /// Reads the job's own properties from `launchctl print system/<label>`, which indents them by one tab; nested
    /// blocks such as endpoints have their own `state` lines.
    public init(launchctlPrint output: String) {
        for line in output.split(separator: "\n") {
            guard line.hasPrefix("\t"), !line.hasPrefix("\t\t"), let equals = line.firstIndex(of: "=") else { continue }
            let key = line[..<equals].trimmingCharacters(in: .whitespaces)
            let value = line[line.index(after: equals)...].trimmingCharacters(in: .whitespaces)
            switch key {
            case "state": state = value
            case "runs": runs = Int(value)
            case "pid": pid = Int(value)
            case "last exit code": lastExitCode = Int(value.prefix { $0.isNumber || $0 == "-" })
            default: break
            }
        }
    }
}

public enum LaunchdLookup: Equatable, Sendable {
    case loaded(LaunchdJob)
    /// launchd has no job by that label.
    case notLoaded
    case unreadable
}

/// Looks up harbord's job in launchd.
public protocol DaemonJobProbe: Sendable {
    func lookup() async -> LaunchdLookup
}

/// Asks `launchctl`, which shows a system job's state without root.
public struct LaunchctlProbe: DaemonJobProbe {
    public static let harbordLabel = "io.github.atiannicelli.snug-harbor.daemon"

    public let label: String

    public init(label: String = LaunchctlProbe.harbordLabel) {
        self.label = label
    }

    public func lookup() async -> LaunchdLookup {
        let label = label
        return await withCheckedContinuation { continuation in
            DispatchQueue.global().async { continuation.resume(returning: Self.run(label)) }
        }
    }

    static func run(_ label: String) -> LaunchdLookup {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/bin/launchctl")
        process.arguments = ["print", "system/\(label)"]
        let pipe = Pipe()
        process.standardOutput = pipe
        process.standardError = pipe
        do { try process.run() } catch { return .unreadable }
        let output = String(decoding: pipe.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
        process.waitUntilExit()
        if process.terminationStatus != 0 { return output.contains("Could not find service") ? .notLoaded : .unreadable }
        return .loaded(LaunchdJob(launchctlPrint: output))
    }
}

/// A stand-in for development against the mock and for tests.
public final class FakeDaemonJobProbe: DaemonJobProbe, @unchecked Sendable {
    private let lock = NSLock()
    private var _result: LaunchdLookup

    public init(_ result: LaunchdLookup = .unreadable) {
        _result = result
    }

    public var result: LaunchdLookup {
        get { lock.withLock { _result } }
        set { lock.withLock { _result = newValue } }
    }

    public func lookup() async -> LaunchdLookup { result }
}

/// Why harbord is installed but not answering, as far as launchd can tell, and what to do about it.
public enum DaemonStall: Equatable, Sendable {
    /// launchd keeps failing to start harbord's program. It records that as exit code 78 (`EX_CONFIG`); harbord
    /// itself never exits with it.
    case cantStart(attempts: Int)
    /// harbord starts and then exits with an error.
    case keepsExiting(code: Int)
    /// harbord is running but its admin socket isn't answering.
    case running
    /// macOS lists harbord as installed, but launchd has no job for it.
    case notLoaded
    case unknown

    public static let resetCommand = "sudo sfltool resetbtm"
    static let logPath = "/Library/Logs/SnugHarbor/harbord.log"

    public init(_ lookup: LaunchdLookup) {
        switch lookup {
        case .notLoaded:
            self = .notLoaded
        case .unreadable:
            self = .unknown
        case .loaded(let job):
            if job.state == "running" {
                self = .running
            } else if job.lastExitCode == 78 {
                self = .cantStart(attempts: job.runs ?? 0)
            } else if let code = job.lastExitCode, code != 0 {
                self = .keepsExiting(code: code)
            } else {
                self = .unknown
            }
        }
    }

    public var message: String {
        let restart = "Restart this Mac, then open Snug Harbor. If harbord still doesn't answer, run the command below in Terminal, restart again, then open Snug Harbor and install harbord again. The command resets background items for every app, so other apps may ask to be allowed again."
        switch self {
        case .cantStart(let attempts):
            let tries = attempts > 1 ? " after \(attempts) tries" : ""
            return "macOS can't start harbord\(tries). This can happen after Snug Harbor is uninstalled and installed again. \(restart)"
        case .notLoaded:
            return "macOS lists harbord as installed but hasn't started it. \(restart)"
        case .unknown:
            return "harbord isn't answering. \(restart)"
        case .running:
            return "harbord is running but isn't answering. Restart this Mac; if that doesn't help, \(Self.logPath) may say why."
        case .keepsExiting(let code):
            return "harbord keeps stopping with exit code \(code). \(Self.logPath) says why."
        }
    }

    /// The Terminal command `message` refers to, if any.
    public var command: String? {
        switch self {
        case .cantStart, .notLoaded, .unknown: Self.resetCommand
        case .running, .keepsExiting: nil
        }
    }
}
