import Foundation
import RestockHelperShared
import Testing
@testable import RestockHelperCore

private let paths = HelperPaths(restockd: "/Applications/Restock.app/Contents/MacOS/restockd")
private let stateDirCommands = [
    "/bin/mkdir -p '/Library/Application Support/Restock'",
    "/usr/sbin/chown -R _restock:_restock '/Library/Application Support/Restock'",
    "/bin/chmod -h 0755 '/Library/Application Support/Restock'",
    "/bin/mkdir -p /Library/Logs/Restock",
    "/usr/sbin/chown -R _restock:_restock /Library/Logs/Restock",
    "/bin/chmod -h 0755 /Library/Logs/Restock",
    "/bin/mkdir -p '/Library/Application Support/Restock/run'",
    "/usr/sbin/chown -R _restock:admin '/Library/Application Support/Restock/run'",
    "/bin/chmod -h 0750 '/Library/Application Support/Restock/run'",
]

@Suite struct CommandTests {
    @Test func descriptionQuotesForTheShell() {
        #expect(Command("/bin/mkdir", ["-p", "/Volumes/Travel SSD/Restock"]).description == "/bin/mkdir -p '/Volumes/Travel SSD/Restock'")
        #expect(Command("/usr/bin/dscl", [".", "-create", "/Users/_restock", "Password", "*"]).description
            == "/usr/bin/dscl . -create /Users/_restock Password '*'")
        #expect(Command("/bin/echo", ["it's", ""]).description == "/bin/echo 'it'\\''s' ''")
    }

    @Test func dryRunPrintsChangesAndRunsOnlyQueries() throws {
        let inner = RecordingRunner { _ in CommandOutput(stdout: "UniqueID: 401\n") }
        let printed = LogLines()
        let runner = DryRunRunner(inner: inner, print: printed.append)
        let query = try runner.run(Command("/usr/bin/dscl", [".", "-read", "/Users/_restock"], changesSystem: false))
        let change = try runner.run(Command("/usr/bin/pmset", ["-a", "autorestart", "1"]))
        #expect(query.stdout == "UniqueID: 401\n")
        #expect(change == .success)
        #expect(inner.commands.map(\.path) == ["/usr/bin/dscl"])
        #expect(printed.lines == ["# /usr/bin/dscl . -read /Users/_restock", "/usr/bin/pmset -a autorestart 1"])
    }

    @Test func systemRunnerReturnsStatusAndBothStreams() throws {
        let output = try SystemCommandRunner().run(Command("/bin/sh", ["-c", "echo out; echo err >&2; exit 3"]))
        #expect(output == CommandOutput(status: 3, stdout: "out\n", stderr: "err\n"))
        #expect(throws: HelperError.self) {
            try SystemCommandRunner().runChecked(Command("/usr/bin/false", []))
        }
    }

    @Test func systemRunnerDoesNotInheritTheEnvironment() throws {
        setenv("RESTOCK_HELPER_TEST_SECRET", "leak", 1)
        let output = try SystemCommandRunner().run(Command("/usr/bin/env", []))
        #expect(!output.stdout.contains("RESTOCK_HELPER_TEST_SECRET"))
        #expect(output.stdout.contains("PATH=/usr/bin:/bin:/usr/sbin:/sbin"))
    }
}

@Suite struct PrepareServiceTests {
    @Test func createsTheGroupUserAndFoldersOnAFreshMac() throws {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: nil))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(runner.changes == [
            "/usr/bin/dscl . -create /Groups/_restock",
            "/usr/bin/dscl . -create /Groups/_restock PrimaryGroupID 401",
            "/usr/bin/dscl . -create /Groups/_restock RealName 'Restock service'",
            "/usr/bin/dscl . -create /Groups/_restock Password '*'",
            "/usr/bin/dscl . -create /Users/_restock",
            "/usr/bin/dscl . -create /Users/_restock UniqueID 401",
            "/usr/bin/dscl . -create /Users/_restock PrimaryGroupID 401",
            "/usr/bin/dscl . -create /Users/_restock RealName 'Restock service'",
            "/usr/bin/dscl . -create /Users/_restock NFSHomeDirectory /var/empty",
            "/usr/bin/dscl . -create /Users/_restock UserShell /usr/bin/false",
            "/usr/bin/dscl . -create /Users/_restock Password '*'",
            "/usr/bin/dscl . -create /Users/_restock IsHidden 1",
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
        #expect(!runner.changes.contains { $0.contains("/Groups/_restock") })
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_restock UniqueID 450"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_restock PrimaryGroupID 450"))
    }

    @Test func picksAFreeUIDWhenTheGroupsIDIsTaken() throws {
        let runner = RecordingRunner(respond: directory(uid: nil, gid: 441))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_restock UniqueID 400"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Users/_restock PrimaryGroupID 441"))
    }

    @Test func completesARecordLeftHalfMade() throws {
        let runner = RecordingRunner(respond: directory(uid: 460, gid: nil, groupExists: true))
        try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).prepareService()
        #expect(!runner.changes.contains("/usr/bin/dscl . -create /Groups/_restock"))
        #expect(runner.changes.contains("/usr/bin/dscl . -create /Groups/_restock PrimaryGroupID 460"))
        #expect(!runner.changes.contains { $0.contains("/Users/_restock") })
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
            "/bin/mkdir -p /Volumes/Stockpile/Restock/staging",
            "/usr/sbin/chown -R _restock:_restock /Volumes/Stockpile/Restock",
            "/bin/chmod -h 0755 /Volumes/Stockpile/Restock /Volumes/Stockpile/Restock/staging",
            "/usr/bin/touch /Volumes/Stockpile/Restock/staging/.metadata_never_index",
            "/usr/sbin/chown -h _restock:_restock /Volumes/Stockpile/Restock/staging/.metadata_never_index",
            "/usr/bin/tmutil addexclusion /Volumes/Stockpile/Restock/staging",
        ])
    }

    @Test func explainsWhenMacOSBlocksTheDriveUntilFullDiskAccessIsOn() {
        let runner = RecordingRunner { command in
            command.path == "/bin/mkdir"
                ? CommandOutput(status: 1, stderr: "mkdir: /Volumes/Stockpile/Restock: Operation not permitted\n")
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
            "/Volumes/Stockpile/Restock": ItemInfo(kind: .directory, owner: 401),
            "/Volumes/Stockpile/Restock/staging": ItemInfo(kind: .directory, owner: 401),
            "/Volumes/Stockpile/Restock/staging/.metadata_never_index": ItemInfo(kind: .file, owner: 401),
        ]
        try actions(runner, items: items).prepareVolume(mountPoint: stockpile + "/")
        #expect(runner.changes == [
            "/bin/mkdir -p /Volumes/Stockpile/Restock/staging",
            "/usr/sbin/chown -h _restock:_restock /Volumes/Stockpile/Restock /Volumes/Stockpile/Restock/staging",
            "/bin/chmod -h 0755 /Volumes/Stockpile/Restock /Volumes/Stockpile/Restock/staging",
            "/usr/sbin/chown -h _restock:_restock /Volumes/Stockpile/Restock/staging/.metadata_never_index",
            "/usr/bin/tmutil addexclusion /Volumes/Stockpile/Restock/staging",
        ])
    }

    @Test func takesOverADriveFromAnotherMac() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let items = ["/Volumes/Stockpile/Restock": ItemInfo(kind: .directory, owner: 455)]
        try actions(runner, items: items).prepareVolume(mountPoint: stockpile)
        #expect(runner.changes.contains("/usr/sbin/chown -R _restock:_restock /Volumes/Stockpile/Restock"))
    }

    @Test func usesUsersSharedOnTheStartupVolume() throws {
        let runner = RecordingRunner(respond: directory(uid: 401, gid: 401))
        let data = MountInfo(mountedOn: "/System/Volumes/Data", fileSystem: "apfs")
        try actions(runner, mounts: ["/System/Volumes/Data": data]).prepareVolume(mountPoint: "/")
        #expect(runner.changes.first == "/bin/mkdir -p /Users/Shared/Restock/staging")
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
        let items = ["/Volumes/Stockpile/Restock": ItemInfo(kind: .symlink, owner: 501)]
        #expect(throws: HelperError.symlink("/Volumes/Stockpile/Restock")) {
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
        #expect(printed.lines.contains("/usr/sbin/chown -R _restock:_restock /Volumes/Stockpile/Restock"))
    }

    @Test func aTimeMachineFailureDoesNotBlockAdoption() throws {
        let runner = RecordingRunner { command in
            command.path == "/usr/bin/tmutil" ? CommandOutput(status: 1, stderr: "not supported") : directory(uid: 401, gid: 401)(command)
        }
        try actions(runner).prepareVolume(mountPoint: stockpile)
        #expect(runner.changes.last == "/usr/bin/tmutil addexclusion /Volumes/Stockpile/Restock/staging")
    }
}

@Suite struct ApplySettingTests {
    @Test func eachSettingRunsTheDocumentedCommand() throws {
        let probe = FakeProbe(items: [paths.restockd: ItemInfo(kind: .file, owner: 0)])
        let expected: [ReadinessSetting: [String]] = [
            .autorestart: ["/usr/bin/pmset -a autorestart 1"],
            .noSleep: ["/usr/bin/pmset -a sleep 0 disksleep 0 womp 1"],
            .automount: ["/usr/bin/defaults write /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin -bool true"],
            .upsHalt: ["/usr/bin/pmset -u haltlevel 20 haltremain 10"],
            .firewallAllow: [
                "/usr/libexec/ApplicationFirewall/socketfilterfw --add /Applications/Restock.app/Contents/MacOS/restockd",
                "/usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /Applications/Restock.app/Contents/MacOS/restockd",
            ],
        ]
        for setting in ReadinessSetting.allCases {
            let runner = RecordingRunner()
            try HelperActions(runner: runner, probe: probe, paths: paths).apply(setting)
            #expect(runner.changes == expected[setting], "\(setting)")
        }
    }

    @Test func firewallNeedsRestockd() {
        let runner = RecordingRunner()
        #expect(throws: HelperError.restockdMissing(paths.restockd)) {
            try HelperActions(runner: runner, probe: FakeProbe(), paths: paths).apply(.firewallAllow)
        }
        #expect(runner.commands.isEmpty)
    }

    @Test func restockdIsFoundNextToTheHelper() {
        let helper = URL(fileURLWithPath: "/Applications/Restock 2.app/Contents/MacOS/restock-helper")
        #expect(HelperPaths.forHelper(at: helper).restockd == "/Applications/Restock 2.app/Contents/MacOS/restockd")
        #expect(HelperPaths.enclosingApp(of: helper)?.path == "/Applications/Restock 2.app")
        let loose = URL(fileURLWithPath: "/tmp/build/restock-helper")
        #expect(HelperPaths.enclosingApp(of: loose) == nil)
        #expect(HelperPaths.forHelper(at: loose).restockd == "/Applications/Restock.app/Contents/MacOS/restockd")
    }
}

@Suite struct ContainerRuntimeTests {
    static let pkg = "/Volumes/Media/Restock/runtimes/runtime-container/container-1.7.1-installer-signed.pkg"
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
            case "/usr/bin/mktemp": CommandOutput(stdout: "/private/tmp/restock-container.ab12\n")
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
        #expect(runner.commands.first { $0.path == "/usr/sbin/pkgutil" }?.arguments == ["--check-signature", "/private/tmp/restock-container.ab12/container.pkg"])
        #expect(runner.changes == [
            "/usr/bin/mktemp -d /private/tmp/restock-container.XXXXXX",
            "/bin/cp \(Self.pkg) /private/tmp/restock-container.ab12/container.pkg",
            "/usr/sbin/installer -pkg /private/tmp/restock-container.ab12/container.pkg -target /",
            "/bin/rm -rf /private/tmp/restock-container.ab12",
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
        let url = FileManager.default.temporaryDirectory.appendingPathComponent("restock-hash-\(UUID().uuidString)")
        try Data("abc".utf8).write(to: url)
        defer { try? FileManager.default.removeItem(at: url) }
        #expect(try HelperActions.fileSHA256(url.path) == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
    }
}
