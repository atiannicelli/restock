import Foundation
import HarborHelperShared
import Testing
@testable import HarborHelperCore

private let paths = HelperPaths(harbord: "/Applications/SnugHarbor.app/Contents/MacOS/harbord")
private let stateDirCommands = [
    "/bin/mkdir -p '/Library/Application Support/SnugHarbor'",
    "/usr/sbin/chown -R _harbor:_harbor '/Library/Application Support/SnugHarbor'",
    "/bin/chmod -h 0755 '/Library/Application Support/SnugHarbor'",
    "/bin/mkdir -p /Library/Logs/SnugHarbor",
    "/usr/sbin/chown -R _harbor:_harbor /Library/Logs/SnugHarbor",
    "/bin/chmod -h 0755 /Library/Logs/SnugHarbor",
    "/bin/mkdir -p '/Library/Application Support/SnugHarbor/run'",
    "/usr/sbin/chown -R _harbor:admin '/Library/Application Support/SnugHarbor/run'",
    "/bin/chmod -h 0750 '/Library/Application Support/SnugHarbor/run'",
]

@Suite struct CommandTests {
    @Test func descriptionQuotesForTheShell() {
        #expect(Command("/bin/mkdir", ["-p", "/Volumes/Travel SSD/SnugHarbor"]).description == "/bin/mkdir -p '/Volumes/Travel SSD/SnugHarbor'")
        #expect(Command("/usr/bin/dscl", [".", "-create", "/Users/_harbor", "Password", "*"]).description
            == "/usr/bin/dscl . -create /Users/_harbor Password '*'")
        #expect(Command("/bin/echo", ["it's", ""]).description == "/bin/echo 'it'\\''s' ''")
    }

    @Test func dryRunPrintsChangesAndRunsOnlyQueries() throws {
        let inner = RecordingRunner { _ in CommandOutput(stdout: "UniqueID: 401\n") }
        let printed = LogLines()
        let runner = DryRunRunner(inner: inner, print: printed.append)
        let query = try runner.run(Command("/usr/bin/dscl", [".", "-read", "/Users/_harbor"], changesSystem: false))
        let change = try runner.run(Command("/usr/bin/pmset", ["-a", "autorestart", "1"]))
        #expect(query.stdout == "UniqueID: 401\n")
        #expect(change == .success)
        #expect(inner.commands.map(\.path) == ["/usr/bin/dscl"])
        #expect(printed.lines == ["# /usr/bin/dscl . -read /Users/_harbor", "/usr/bin/pmset -a autorestart 1"])
    }

    @Test func systemRunnerReturnsStatusAndBothStreams() throws {
        let output = try SystemCommandRunner().run(Command("/bin/sh", ["-c", "echo out; echo err >&2; exit 3"]))
        #expect(output == CommandOutput(status: 3, stdout: "out\n", stderr: "err\n"))
        #expect(throws: HelperError.self) {
            try SystemCommandRunner().runChecked(Command("/usr/bin/false", []))
        }
    }

    @Test func systemRunnerDoesNotInheritTheEnvironment() throws {
        setenv("HARBOR_HELPER_TEST_SECRET", "leak", 1)
        let output = try SystemCommandRunner().run(Command("/usr/bin/env", []))
        #expect(!output.stdout.contains("HARBOR_HELPER_TEST_SECRET"))
        #expect(output.stdout.contains("PATH=/usr/bin:/bin:/usr/sbin:/sbin"))
    }
}

@Suite struct PrepareServiceTests {
    @Test func createsTheGroupUserAndFoldersOnAFreshMac() throws {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: nil))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(runner.changes == [
            "/usr/bin/dscl . -create /Groups/_harbor",
            "/usr/bin/dscl . -create /Groups/_harbor PrimaryGroupID 401",
            "/usr/bin/dscl . -create /Groups/_harbor RealName 'Snug Harbor service'",
            "/usr/bin/dscl . -create /Groups/_harbor Password '*'",
            "/usr/bin/dscl . -create /Users/_harbor",
            "/usr/bin/dscl . -create /Users/_harbor UniqueID 401",
            "/usr/bin/dscl . -create /Users/_harbor PrimaryGroupID 401",
            "/usr/bin/dscl . -create /Users/_harbor RealName 'Snug Harbor service'",
            "/usr/bin/dscl . -create /Users/_harbor NFSHomeDirectory /var/empty",
            "/usr/bin/dscl . -create /Users/_harbor UserShell /usr/bin/false",
            "/usr/bin/dscl . -create /Users/_harbor Password '*'",
            "/usr/bin/dscl . -create /Users/_harbor IsHidden 1",
        ] + stateDirCommands)
    }

    @Test func leavesAnExistingAccountAlone() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(runner.changes == stateDirCommands)
        #expect(!runner.commands.contains { $0.arguments.contains("-list") })
    }

    @Test func addsTheMissingUserWithTheGroupsID() throws {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: 450))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(!runner.changes.contains { $0.contains("/Groups/_harbor") })
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_harbor UniqueID 450"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_harbor PrimaryGroupID 450"))
    }

    @Test func picksAFreeUIDWhenTheGroupsIDIsTaken() throws {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: 441))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_harbor UniqueID 400"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_harbor PrimaryGroupID 441"))
    }

    @Test func completesARecordLeftHalfMade() throws {
        let runner = RecordingRunner(respond: directory(uid: 460, gid: nil, groupExists: true))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(!runner.changes.contains("/usr/bin/dscl . -create /Groups/_harbor"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Groups/_harbor PrimaryGroupID 460"))
        #expect(!runner.changes.contains { $0.contains("/Users/_harbor") })
    }

    @Test func failsWhenNoIDIsFree() {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: nil, takenUIDs: Array(400...499)))
        #expect(throws: HelperError.noFreeID) {
            try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        }
        #expect(runner.changes.isEmpty)
    }

    @Test func refusesASymlinkedStateFolder() {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let probe = FakeProbe(items: [paths.stateDir: ItemInfo(kind: .symlink, owner: 501)])
        #expect(throws: HelperError.symlink(paths.stateDir)) {
            try HelperActions(runner: runner, probe: probe, paths: paths).prepareService()
        }
        #expect(runner.changes.isEmpty)
    }

    @Test func stopsAtTheFirstFailedCommand() {
        let runner = RecordingRunner { command in
            command.path == "/usr/sbin/chown" ? CommandOutput(status: 1, stderr: "chown: illegal user name") : directory(uid: 401, gid: 401)(command)
        }
        #expect {
            try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        } throws: { error in
            (error as? HelperError)?.errorDescription?.contains("illegal user name") == true
        }
        #expect(runner.changes.count == 2)
    }
}

@Suite struct PrepareVolumeTests {
    private let stockpile = "/Volumes/Stockpile"
    private let apfs = MountInfo(mountedOn: "/Volumes/Stockpile", fileSystem: "apfs")

    private func actions(_ runner: RecordingRunner, mounts: [String: MountInfo]? = nil, items: [String: ItemInfo] = [:]) -> HelperActions {
        HelperActions(runner: runner, probe: FakeProbe(mounts: mounts ?? [stockpile: apfs], items: items), paths: paths)
    }

    @Test func preparesANewExternalDrive() throws {
        var mount = apfs
        mount.ignoresOwnership = true
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        try actions(runner, mounts: [stockpile: mount]).prepareVolume(mountPoint: stockpile)
        #expect(runner.changes == [
            "/usr/sbin/diskutil enableOwnership /Volumes/Stockpile",
            "/bin/mkdir -p /Volumes/Stockpile/SnugHarbor/staging",
            "/usr/sbin/chown -R _harbor:_harbor /Volumes/Stockpile/SnugHarbor",
            "/bin/chmod -h 0755 /Volumes/Stockpile/SnugHarbor /Volumes/Stockpile/SnugHarbor/staging",
            "/usr/bin/touch /Volumes/Stockpile/SnugHarbor/staging/.metadata_never_index",
            "/usr/sbin/chown -h _harbor:_harbor /Volumes/Stockpile/SnugHarbor/staging/.metadata_never_index",
            "/usr/bin/tmutil addexclusion /Volumes/Stockpile/SnugHarbor/staging",
        ])
    }

    @Test func explainsWhenMacOSBlocksTheDriveUntilFullDiskAccessIsOn() {
        let runner = RecordingRunner { command in
            command.path == "/bin/mkdir"
                ? CommandOutput(status: 1, stderr: "mkdir: /Volumes/Stockpile/SnugHarbor: Operation not permitted\n")
                : directory(uid: 401, gid: 401)(command)
        }
        #expect(throws: HelperError.fullDiskAccessRequired(stockpile)) {
            try actions(runner).prepareVolume(mountPoint: stockpile)
        }
        #expect(runner.commands.last?.path == "/bin/mkdir")
    }

    @Test func doesNotWalkAFolderItAlreadyOwns() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let items = [
            "/Volumes/Stockpile/SnugHarbor": ItemInfo(kind: .directory, owner: 401),
            "/Volumes/Stockpile/SnugHarbor/staging": ItemInfo(kind: .directory, owner: 401),
            "/Volumes/Stockpile/SnugHarbor/staging/.metadata_never_index": ItemInfo(kind: .file, owner: 401),
        ]
        try actions(runner, items: items).prepareVolume(mountPoint: stockpile + "/")
        #expect(runner.changes == [
            "/bin/mkdir -p /Volumes/Stockpile/SnugHarbor/staging",
            "/usr/sbin/chown -h _harbor:_harbor /Volumes/Stockpile/SnugHarbor /Volumes/Stockpile/SnugHarbor/staging",
            "/bin/chmod -h 0755 /Volumes/Stockpile/SnugHarbor /Volumes/Stockpile/SnugHarbor/staging",
            "/usr/sbin/chown -h _harbor:_harbor /Volumes/Stockpile/SnugHarbor/staging/.metadata_never_index",
            "/usr/bin/tmutil addexclusion /Volumes/Stockpile/SnugHarbor/staging",
        ])
    }

    @Test func takesOverADriveFromAnotherMac() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let items = ["/Volumes/Stockpile/SnugHarbor": ItemInfo(kind: .directory, owner: 455)]
        try actions(runner, items: items).prepareVolume(mountPoint: stockpile)
        #expect(runner.changes.contains("/usr/sbin/chown -R _harbor:_harbor /Volumes/Stockpile/SnugHarbor"))
    }

    @Test func usesUsersSharedOnTheStartupVolume() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let data = MountInfo(mountedOn: "/System/Volumes/Data", fileSystem: "apfs")
        try actions(runner, mounts: ["/System/Volumes/Data": data]).prepareVolume(mountPoint: "/")
        #expect(runner.changes.first == "/bin/mkdir -p /Users/Shared/SnugHarbor/staging")
        #expect(!runner.changes.contains { $0.contains("diskutil") })
    }

    @Test(arguments: ["/tmp", "Volumes/Stockpile", "/Volumes", "/Volumes/", "/Volumes/a/b", "/Volumes/..", "/Volumes/.", "/Users/Shared"])
    func rejectsPathsThatAreNotVolumes(_ path: String) {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        #expect(throws: HelperError.invalidMountPoint(path)) {
            try actions(runner).prepareVolume(mountPoint: path)
        }
        #expect(runner.commands.isEmpty)
    }

    @Test func rejectsDrivesItCannotOwn() {
        let cases: [(MountInfo, HelperError)] = [
            (MountInfo(mountedOn: "/", fileSystem: "apfs"), .notMounted(stockpile)),
            (MountInfo(mountedOn: stockpile, fileSystem: "smbfs", isLocal: false), .notLocal(stockpile)),
            (MountInfo(mountedOn: stockpile, fileSystem: "apfs", isReadOnly: true), .readOnly(stockpile)),
            (MountInfo(mountedOn: stockpile, fileSystem: "exfat", ignoresOwnership: true), .unsupportedFileSystem(stockpile, "exfat")),
        ]
        for (mount, expected) in cases {
            let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
            #expect(throws: expected) {
                try actions(runner, mounts: [stockpile: mount]).prepareVolume(mountPoint: stockpile)
            }
            #expect(runner.changes.isEmpty)
        }
        #expect(throws: HelperError.notMounted("/Volumes/Gone")) {
            try actions(RecordingRunner()).prepareVolume(mountPoint: "/Volumes/Gone")
        }
    }

    @Test func refusesToFollowASymlink() {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let items = ["/Volumes/Stockpile/SnugHarbor": ItemInfo(kind: .symlink, owner: 501)]
        #expect(throws: HelperError.symlink("/Volumes/Stockpile/SnugHarbor")) {
            try actions(runner, items: items).prepareVolume(mountPoint: stockpile)
        }
        #expect(runner.changes.isEmpty)
    }

    @Test func needsTheServiceAccount() {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: nil))
        #expect(throws: HelperError.serviceUserMissing) {
            try actions(runner).prepareVolume(mountPoint: stockpile)
        }
        #expect(runner.changes.isEmpty)
    }

    @Test func dryRunPreviewsWithoutTheServiceAccount() throws {
        let printed = LogLines()
        let runner = DryRunRunner(inner: RecordingRunner(respond: directory(uid: nil, gid: nil)), print: printed.append)
        try HelperActions(runner: runner, probe: FakeProbe(mounts: [stockpile: apfs]), paths: paths).prepareVolume(mountPoint: stockpile)
        #expect(printed.lines.contains("/usr/sbin/chown -R _harbor:_harbor /Volumes/Stockpile/SnugHarbor"))
    }

    @Test func aTimeMachineFailureDoesNotBlockAdoption() throws {
        let runner = RecordingRunner { command in
            command.path == "/usr/bin/tmutil" ? CommandOutput(status: 1, stderr: "not supported") : directory(uid: 401, gid: 401)(command)
        }
        try actions(runner).prepareVolume(mountPoint: stockpile)
        #expect(runner.changes.last == "/usr/bin/tmutil addexclusion /Volumes/Stockpile/SnugHarbor/staging")
    }
}

@Suite struct ApplySettingTests {
    @Test func eachSettingRunsTheDocumentedCommand() throws {
        let probe = FakeProbe(items: [paths.harbord: ItemInfo(kind: .file, owner: 0)])
        let expected: [ReadinessSetting: [String]] = [
            .autorestart: ["/usr/bin/pmset -a autorestart 1"],
            .noSleep: ["/usr/bin/pmset -a sleep 0 disksleep 0 womp 1"],
            .automount: ["/usr/bin/defaults write /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin -bool true"],
            .upsHalt: ["/usr/bin/pmset -u haltlevel 20 haltremain 10"],
            .firewallAllow: [
                "/usr/libexec/ApplicationFirewall/socketfilterfw --add /Applications/SnugHarbor.app/Contents/MacOS/harbord",
                "/usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /Applications/SnugHarbor.app/Contents/MacOS/harbord",
            ],
        ]
        for setting in ReadinessSetting.allCases {
            let runner = RecordingRunner()
            try HelperActions(runner: runner, probe: probe, paths: paths).apply(setting)
            #expect(runner.changes == expected[setting], "\(setting)")
        }
    }

    @Test func firewallNeedsHarbord() {
        let runner = RecordingRunner()
        #expect(throws: HelperError.harbordMissing(paths.harbord)) {
            try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).apply(.firewallAllow)
        }
        #expect(runner.commands.isEmpty)
    }

    @Test func harbordIsFoundNextToTheHelper() {
        let helper = URL(fileURLWithPath: "/Applications/SnugHarbor 2.app/Contents/MacOS/harbor-helper")
        #expect(HelperPaths.forHelper(at: helper).harbord == "/Applications/SnugHarbor 2.app/Contents/MacOS/harbord")
        #expect(HelperPaths.enclosingApp(of: helper)?.path == "/Applications/SnugHarbor 2.app")
        let loose = URL(fileURLWithPath: "/tmp/build/harbor-helper")
        #expect(HelperPaths.enclosingApp(of: loose) == nil)
        #expect(HelperPaths.forHelper(at: loose).harbord == "/Applications/SnugHarbor.app/Contents/MacOS/harbord")
    }
}

@Suite struct ContainerRuntimeTests {
    static let pkg = "/Volumes/Media/SnugHarbor/runtimes/runtime-container/container-1.7.1-installer-signed.pkg"
    static let good = "b6739caf3d47ca53a78f1a7edf32521420a75c7941838c3cefa75f30b80f5a97"
    static let appleSigned = """
        Package "container.pkg":
           Status: signed by a developer certificate issued by Apple for distribution
           Notarization: trusted by the Apple notary service
           Signed with a trusted timestamp on: 2026-11-04 18:22:10 +0000
           Certificate Chain:
            1. Developer ID Installer: Apple Inc. - Containerization (UPBK2H6LZM)
               Expires: 2031-02-01 22:12:15 +0000
            2. Developer ID Certification Authority
            3. Apple Root CA

        """

    static func runner(signature: String = appleSigned, status: Int32 = 0) -> RecordingRunner {
        RecordingRunner { command in
            switch command.path {
            case "/usr/bin/mktemp": CommandOutput(stdout: "/private/tmp/harbor-container.ab12\n")
            case "/usr/sbin/pkgutil": CommandOutput(status: status, stdout: signature)
            default: .success
            }
        }
    }

    static func actions(_ runner: RecordingRunner, hash: String = good, item: ItemInfo? = ItemInfo(kind: .file, owner: 401)) -> HelperActions {
        HelperActions(runner: runner, probe: FakeProbe(items: item.map { [pkg: $0] } ?? [:]), paths: paths, sha256: { _ in hash })
    }

    @Test func installsACopyOfATestedAppleSignedPackage() throws {
        let runner = Self.runner()
        let version = try Self.actions(runner).installContainerRuntime(package: Self.pkg)
        #expect(version == "1.7.1")
        #expect(runner.commands.first { $0.path == "/usr/sbin/pkgutil" }?.arguments == ["--check-signature", "/private/tmp/harbor-container.ab12/container.pkg"])
        #expect(runner.changes == [
            "/usr/bin/mktemp -d /private/tmp/harbor-container.XXXXXX",
            "/bin/cp \(Self.pkg) /private/tmp/harbor-container.ab12/container.pkg",
            "/usr/sbin/installer -pkg /private/tmp/harbor-container.ab12/container.pkg -target /",
            "/bin/rm -rf /private/tmp/harbor-container.ab12",
        ])
    }

    @Test func refusesAnUntestedRelease() {
        let runner = Self.runner()
        #expect(throws: HelperError.self) { try Self.actions(runner, hash: String(repeating: "0", count: 64)).installContainerRuntime(package: Self.pkg) }
        #expect(!runner.changes.contains { $0.hasPrefix("/usr/sbin/installer") })
    }

    @Test func refusesAnotherSigner() {
        let other = Self.appleSigned.replacingOccurrences(of: "Apple Inc. - Containerization (UPBK2H6LZM)", with: "Someone Else (ABCDE12345)")
        for runner in [Self.runner(signature: other), Self.runner(status: 1),
                       Self.runner(signature: Self.appleSigned.replacingOccurrences(of: "issued by Apple for distribution", with: "issued by Apple (Development)"))] {
            #expect(throws: HelperError.self) { try Self.actions(runner).installContainerRuntime(package: Self.pkg) }
            #expect(!runner.changes.contains { $0.hasPrefix("/usr/sbin/installer") })
        }
    }

    @Test func refusesSymlinksAndOddPaths() {
        let runner = Self.runner()
        #expect(throws: HelperError.symlink(Self.pkg)) {
            try Self.actions(runner, item: ItemInfo(kind: .symlink, owner: 401)).installContainerRuntime(package: Self.pkg)
        }
        #expect(throws: HelperError.self) { try Self.actions(runner).installContainerRuntime(package: "relative.pkg") }
        #expect(throws: HelperError.self) { try Self.actions(runner, item: nil).installContainerRuntime(package: Self.pkg) }
        #expect(runner.commands.isEmpty)
    }

    @Test func theHelperPinsTheCatalogsPackage() throws {
        let item = URL(fileURLWithPath: #filePath).deletingLastPathComponent()
            .appendingPathComponent("../../../catalog/items/runtime-container.yaml").standardizedFileURL
        let yaml = try String(contentsOf: item, encoding: .utf8)
        func value(_ key: String) -> String? {
            yaml.split(separator: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
                .first { $0.hasPrefix(key + ": ") }.map { String($0.dropFirst(key.count + 2)) }
        }
        let hash = try #require(value("value"))
        #expect(HelperActions.containerPackages[hash] == value("version"))
    }

    @Test func hashesFiles() throws {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("harbor-hash-\(UUID().uuidString)")
        try Data("abc".utf8).write(to: url)
        defer { try? FileManager.default.removeItem(at: url) }
        #expect(try HelperActions.fileSHA256(url.path) == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
    }
}
