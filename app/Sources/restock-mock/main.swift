import Foundation
import RestockMock

let usage = """
    usage: restock-mock [--socket PATH] [--fresh] [--speed N] [--frozen]

      --socket PATH  Unix socket to listen on (default: $TMPDIR/restock-mock.sock)
      --fresh        Start as a first run: nothing stocked and setup not finished
      --speed N      Multiply download rates by N so jobs finish quickly (default: 1)
      --frozen       Never advance jobs, for repeatable screenshots

    Point the app at it with RESTOCK_ADMIN_SOCKET=PATH.
    """

var socket = (ProcessInfo.processInfo.environment["TMPDIR"] ?? "/tmp/") + "restock-mock.sock"
var fresh = false
var options = MockAdminAPI.Options()
var arguments = CommandLine.arguments.dropFirst()
while let argument = arguments.popFirst() {
    switch argument {
    case "--socket": socket = arguments.popFirst() ?? socket
    case "--fresh": fresh = true
    case "--frozen": options.tick = nil
    case "--speed":
        guard let value = arguments.popFirst().flatMap(Double.init), value > 0 else {
            FileHandle.standardError.write(Data("--speed needs a positive number\n".utf8))
            exit(64)
        }
        options.speed = value
    case "-h", "--help":
        print(usage)
        exit(0)
    default:
        FileHandle.standardError.write(Data("unknown option \(argument)\n\(usage)\n".utf8))
        exit(64)
    }
}

socket = (socket as NSString).standardizingPath
signal(SIGPIPE, SIG_IGN)
print("restock-mock listening on \(socket)\(fresh ? " (first run)" : "")")
print("export RESTOCK_ADMIN_SOCKET=\(socket)")
do {
    try await MockAdminAPI.serve(socketPath: socket, fresh: fresh, options: options)
} catch {
    FileHandle.standardError.write(Data("restock-mock: \(error)\n".utf8))
    exit(1)
}
