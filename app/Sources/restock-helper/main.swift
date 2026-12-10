import Foundation
import RestockHelperCore
import RestockHelperShared

let usage = """
    usage: restock-helper                          run as the XPC service (launchd starts it on demand)
           restock-helper [--dry-run] prepare-service
           restock-helper [--dry-run] adopt-volume <mount point>
           restock-helper [--dry-run] install-container-runtime <container-*.pkg>
           restock-helper [--dry-run] apply <\(ReadinessSetting.allCases.map(\.rawValue).joined(separator: "|"))>
           restock-helper --ping                   call the installed helper as a client; it should refuse
           restock-helper --version

    --dry-run prints the commands that would change the system, with read-only queries as comments, and changes
    nothing. Without it the commands need root.
    """

let executable = Bundle.main.executableURL?.resolvingSymlinksInPath() ?? URL(fileURLWithPath: CommandLine.arguments[0])
let app = HelperPaths.enclosingApp(of: executable)
let version: String = {
    guard let app, let info = Bundle(url: app)?.infoDictionary else { return "dev" }
    let short = info["CFBundleShortVersionString"] as? String ?? "?"
    let build = info["CFBundleVersion"] as? String ?? "?"
    return "\(short) (\(build))"
}()

func fail(_ message: String, status: Int32 = 1) -> Never {
    FileHandle.standardError.write(Data((message + "\n").utf8))
    exit(status)
}

func serve() -> Never {
    let activity = Activity()
    let actions = HelperActions(runner: SystemCommandRunner(), paths: .forHelper(at: executable))
    let validator = CallerValidator(app: app)
    let delegate = HelperListenerDelegate(
        service: HelperService(actions: actions, version: version, activity: activity),
        activity: activity,
        validate: { validator.accept($0) }
    )
    let listener = NSXPCListener(machServiceName: HelperIdentity.machServiceName)
    listener.delegate = delegate
    listener.resume()
    let timer = DispatchSource.makeTimerSource(queue: .global())
    timer.schedule(deadline: .now() + 5, repeating: 5)
    timer.setEventHandler {
        if activity.isIdle(for: 30) { exit(0) }
    }
    timer.resume()
    withExtendedLifetime((listener, delegate, timer)) { dispatchMain() }
}

func ping() -> Never {
    let connection = NSXPCConnection(machServiceName: HelperIdentity.machServiceName, options: .privileged)
    connection.remoteObjectInterface = HelperIdentity.interface()
    connection.resume()
    let proxy = connection.remoteObjectProxyWithErrorHandler { error in
        print("refused or not running: \(error.localizedDescription)")
        print("check the log for a \"rejected pid\" line to tell which")
        exit(0)
    }
    guard let helper = proxy as? RestockHelperProtocol else { fail("unexpected proxy type") }
    helper.getVersion { version in
        print("accepted by restock-helper \(version): caller validation is NOT working")
        exit(2)
    }
    DispatchQueue.global().asyncAfter(deadline: .now() + 10) { fail("no answer in 10 seconds") }
    dispatchMain()
}

var arguments = Array(CommandLine.arguments.dropFirst())
let dryRun = arguments.first == "--dry-run"
if dryRun { arguments.removeFirst() }

guard let command = arguments.first else {
    if dryRun { fail(usage, status: 64) }
    serve()
}

switch command {
case "--version":
    print(version)
    exit(0)
case "--ping":
    ping()
case "-h", "--help":
    print(usage)
    exit(0)
default:
    break
}

if !dryRun, geteuid() != 0 { fail(HelperError.notRoot.localizedDescription) }
let runner: any CommandRunner = dryRun ? DryRunRunner() : SystemCommandRunner()
let actions = HelperActions(runner: runner, paths: .forHelper(at: executable))
do {
    switch (command, arguments.count) {
    case ("prepare-service", 1):
        try actions.prepareService()
    case ("adopt-volume", 2):
        try actions.prepareVolume(mountPoint: arguments[1])
    case ("install-container-runtime", 2):
        let version = try actions.installContainerRuntime(package: arguments[1])
        print(dryRun ? "would install container \(version)" : "installed container \(version)")
    case ("apply", 2):
        guard let setting = ReadinessSetting(rawValue: arguments[1]) else { fail(usage, status: 64) }
        try actions.apply(setting)
    default:
        fail(usage, status: 64)
    }
} catch {
    fail("restock-helper: \(error.localizedDescription)")
}
