import Foundation
import HarborAPI
import HarborHelperShared
import HarborKit
import Testing
@testable import HarborHelperCore

private let app = URL(fileURLWithPath: "/Applications/SnugHarbor.app")
private let teamRequirement = "anchor apple generic and identifier \"io.github.atiannicelli.snug-harbor\" and certificate leaf[subject.OU] = \"ABCDE12345\""
private let adhocRequirement = "identifier \"io.github.atiannicelli.snug-harbor\" and cdhash H\"0123456789abcdef0123456789abcdef01234567\""

@Suite struct CallerValidatorTests {
    private func validator(_ signing: FakeSigning, app: URL? = app) -> (CallerValidator, LogLines) {
        let log = LogLines()
        return (CallerValidator(signing: signing, app: app, log: log.append), log)
    }

    @Test func acceptsTheTeamsAppAndPinsTheRequirement() {
        let (validator, log) = validator(FakeSigning(teamID: "ABCDE12345", appHash: "ignored", satisfied: [4242: teamRequirement]))
        let peer = FakePeer()
        #expect(validator.accept(peer))
        #expect(peer.requirement == teamRequirement)
        #expect(log.lines.isEmpty)
    }

    @Test func adhocBuildsTrustOnlyTheEnclosingAppsCDHash() {
        let hash = "0123456789abcdef0123456789abcdef01234567"
        let (validator, _) = validator(FakeSigning(appHash: hash, satisfied: [4242: adhocRequirement]))
        let peer = FakePeer()
        #expect(validator.requirement() == adhocRequirement)
        #expect(validator.accept(peer))
        #expect(peer.requirement == adhocRequirement)
    }

    @Test func rejectsAnotherProcess() {
        let (validator, log) = validator(FakeSigning(teamID: "ABCDE12345", satisfied: [4242: teamRequirement]))
        let peer = FakePeer(pid: 999)
        #expect(!validator.accept(peer))
        #expect(peer.requirement == nil)
        #expect(log.lines == ["rejected pid 999: it doesn't satisfy \(teamRequirement)"])
    }

    @Test func rejectsAStandardUser() {
        let (validator, log) = validator(FakeSigning(teamID: "ABCDE12345", satisfied: [4242: teamRequirement]))
        let peer = FakePeer(uid: 502)
        #expect(!validator.accept(peer))
        #expect(peer.requirement == nil)
        #expect(log.lines == ["rejected pid 4242: uid 502 isn't an admin"])
    }

    @Test func rejectsEverythingWithoutATeamOrASignedApp() {
        for (signing, app) in [(FakeSigning(), app), (FakeSigning(appHash: "abc"), nil)] {
            let (validator, log) = validator(signing, app: app)
            #expect(validator.requirement() == nil)
            #expect(!validator.accept(FakePeer()))
            #expect(log.lines.first?.contains("there's no app to trust") == true)
        }
    }

    @Test func requirementsCompile() {
        for requirement in [
            CodeRequirement.app(teamID: "ABCDE12345", adhocCDHash: nil),
            CodeRequirement.app(teamID: nil, adhocCDHash: "0123456789abcdef0123456789abcdef01234567"),
            CodeRequirement.helper(teamID: "ABCDE12345"),
            CodeRequirement.helper(teamID: nil),
        ] {
            #expect(requirement.map(SigningInfo.isValidRequirement) == true, "\(requirement ?? "nil")")
        }
        #expect(!SigningInfo.isValidRequirement("identifier and"))
    }

    @Test func systemSigningRejectsAMissingProcessAndKnowsRoot() {
        let signing = SystemCodeSigning()
        #expect(!signing.process(-1, satisfies: "identifier \"x\""))
        #expect(signing.process(getpid(), satisfies: "identifier \"io.github.atiannicelli.snug-harbor\" and cdhash H\"0000000000000000000000000000000000000000\"") == false)
        #expect(!signing.isAdmin(uid_t(UInt32.max - 1)))
        #expect(signing.isAdmin(0))
    }
}

@Suite struct ActivityTests {
    @Test func idleOnlyAfterTheLastCallEnds() {
        let clock = LockedClock()
        let activity = Activity(now: clock.now)
        #expect(!activity.isIdle(for: 30))
        clock.advance(31)
        #expect(activity.isIdle(for: 30))
        activity.begin()
        clock.advance(60)
        #expect(!activity.isIdle(for: 30))
        activity.end()
        #expect(!activity.isIdle(for: 30))
        clock.advance(30)
        #expect(activity.isIdle(for: 30))
    }
}

final class LockedClock: @unchecked Sendable {
    private let lock = NSLock()
    private var current = Date(timeIntervalSince1970: 1_000_000)
    var now: @Sendable () -> Date { { [self] in lock.withLock { current } } }
    func advance(_ seconds: TimeInterval) { lock.withLock { current += seconds } }
}

/// Runs the real `HelperService` behind an anonymous `NSXPCListener` and calls it with the app's `XPCPrivilegedHelper`.
@Suite(.serialized) struct XPCRoundTripTests {
    final class Server: @unchecked Sendable {
        let listener = NSXPCListener.anonymous()
        let delegate: HelperListenerDelegate
        let runner: RecordingRunner

        init(runner: RecordingRunner = RecordingRunner(respond: directory(uid: 401, gid: 401)), probeFS: String = "apfs",
             validate: @escaping @Sendable (NSXPCConnection) -> Bool = { _ in true }) {
            self.runner = runner
            let probe = FakeProbe(mounts: [
                "/Volumes/Stockpile": MountInfo(mountedOn: "/Volumes/Stockpile", fileSystem: probeFS),
            ])
            let actions = HelperActions(runner: runner, probe: probe, paths: HelperPaths(harbord: "/nonexistent/harbord"))
            delegate = HelperListenerDelegate(service: HelperService(actions: actions, version: "1.2.3 (45)"), validate: validate)
            listener.delegate = delegate
            listener.resume()
        }

        var client: XPCPrivilegedHelper { client() }

        func client(startTimeout: TimeInterval = 20) -> XPCPrivilegedHelper {
            let endpoint = listener.endpoint
            return XPCPrivilegedHelper(makeConnection: { NSXPCConnection(listenerEndpoint: endpoint) }, startTimeout: startTimeout)
        }

        deinit { listener.invalidate() }
    }

    @Test func callsRunTheActionsInTheHelper() async throws {
        let server = Server()
        let client = server.client
        #expect(try await client.version() == "1.2.3 (45)")
        try await client.prepareService()
        try await client.prepareVolume(mountPoint: "/Volumes/Stockpile")
        try await client.apply(.autorestart)
        #expect(server.runner.changes.contains("/bin/mkdir -p /Library/Logs/SnugHarbor"))
        #expect(server.runner.changes.contains("/bin/mkdir -p /Volumes/Stockpile/SnugHarbor/staging"))
        #expect(server.runner.changes.last == "/usr/bin/pmset -a autorestart 1")
    }

    @Test func actionErrorsReachTheApp() async {
        let server = Server()
        let client = server.client
        await #expect(throws: PrivilegedHelperError.failed("harbord isn't at /nonexistent/harbord.")) {
            try await client.apply(.firewallAllow)
        }
        let travel = Server(probeFS: "exfat")
        await #expect(throws: PrivilegedHelperError.failed("/Volumes/Stockpile is formatted as exfat. Erase it as APFS to use it for Snug Harbor.")) {
            try await travel.client.prepareVolume(mountPoint: "/Volumes/Stockpile")
        }
        await #expect(throws: PrivilegedHelperError.failed("Snug Harbor's setup helper can't apply background_item.")) {
            try await client.apply(.backgroundItem)
        }
        #expect(server.runner.changes.isEmpty)
    }

    @Test func aDriveBlockedByMacOSPointsAtFullDiskAccess() async {
        let server = Server(runner: RecordingRunner { command in
            command.path == "/bin/mkdir"
                ? CommandOutput(status: 1, stderr: "mkdir: /Volumes/Stockpile/SnugHarbor: Operation not permitted\n")
                : directory(uid: 401, gid: 401)(command)
        })
        await #expect {
            try await server.client.prepareVolume(mountPoint: "/Volumes/Stockpile")
        } throws: { error in
            guard let error = error as? PrivilegedHelperError,
                  case .needsFullDiskAccess(let message) = error else { return false }
            return error.isFullDiskAccess && message.hasPrefix("macOS won't let Snug Harbor write to /Volumes/Stockpile")
                && message.contains("Full Disk Access")
        }
    }

    // A listener that never resumes stands in for a helper launchd never starts.
    @Test func aHelperThatNeverStartsIsReportedInsteadOfWaitingForever() async {
        let listener = NSXPCListener.anonymous()
        defer { listener.invalidate() }
        let endpoint = listener.endpoint
        let client = XPCPrivilegedHelper(makeConnection: { NSXPCConnection(listenerEndpoint: endpoint) }, startTimeout: 0.2)
        await #expect(throws: PrivilegedHelperError.noAnswer) { try await client.prepareService() }
    }

    @Test func theStartTimeoutDoesNotLimitTheActionItself() async throws {
        let answer = directory(uid: 401, gid: 401)
        let server = Server(runner: RecordingRunner { command in
            Thread.sleep(forTimeInterval: 0.1)
            return answer(command)
        })
        try await server.client(startTimeout: 0.3).prepareService()
        #expect(server.runner.commands.count > 3)
    }

    @Test func aRejectedCallerSeesTheHelperAsUnavailable() async {
        let server = Server(validate: { _ in false })
        await #expect {
            try await server.client.prepareService()
        } throws: { error in
            if case .unavailable = error as? PrivilegedHelperError { return true }
            return false
        }
        #expect(server.runner.commands.isEmpty)
    }

    @Test func theOSEnforcesThePinnedRequirementOnEveryMessage() async {
        let accepted = LogLines()
        let server = Server(validate: { connection in
            let validator = CallerValidator(
                signing: FakeSigning(appHash: "0000000000000000000000000000000000000000", admins: [geteuid()],
                                     satisfied: [connection.processIdentifier: adhocRequirementForZeroes]),
                app: app, log: { _ in }
            )
            let ok = validator.accept(connection)
            accepted.append("\(ok)")
            return ok
        })
        await #expect {
            try await server.client.prepareService()
        } throws: { error in
            if case .unavailable = error as? PrivilegedHelperError { return true }
            return false
        }
        #expect(accepted.lines == ["true"])
        #expect(server.runner.commands.isEmpty)
    }
}

private let adhocRequirementForZeroes = "identifier \"io.github.atiannicelli.snug-harbor\" and cdhash H\"0000000000000000000000000000000000000000\""
