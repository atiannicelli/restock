// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "SnugHarbor",
    platforms: [.macOS("26.0")],
    products: [
        .executable(name: "SnugHarbor", targets: ["SnugHarbor"]),
        .executable(name: "harbor-mock", targets: ["harbor-mock"]),
        .executable(name: "harbor-snapshots", targets: ["harbor-snapshots"]),
        .executable(name: "harbor-helper", targets: ["harbor-helper"]),
    ],
    dependencies: [
        .package(url: "https://github.com/apple/swift-openapi-generator", from: "1.14.0"),
        .package(url: "https://github.com/apple/swift-openapi-runtime", from: "1.13.0"),
        .package(url: "https://github.com/apple/swift-http-types", from: "1.8.0"),
        .package(url: "https://github.com/sparkle-project/Sparkle", from: "2.10.0"),
    ],
    targets: [
        // HTTP/1.1 framing over Unix domain sockets, shared by the client transport and the mock server.
        .target(
            name: "HarborHTTP",
            dependencies: [.product(name: "HTTPTypes", package: "swift-http-types")]
        ),
        // The admin API client, generated from the bundled contract (see Scripts/update-openapi.sh).
        .target(
            name: "HarborAPI",
            dependencies: [
                "HarborHTTP",
                .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
                .product(name: "HTTPTypes", package: "swift-http-types"),
            ],
            plugins: [.plugin(name: "OpenAPIGenerator", package: "swift-openapi-generator")]
        ),
        // View models and app state, independent of SwiftUI views.
        .target(
            name: "HarborKit",
            dependencies: ["HarborAPI", "HarborHelperShared"]
        ),
        // The XPC protocol and code signing requirements shared by the app and harbor-helper.
        .target(name: "HarborHelperShared"),
        // harbor-helper's privileged actions and caller validation, with every system command behind a runner.
        .target(name: "HarborHelperCore", dependencies: ["HarborHelperShared"]),
        // The root LaunchDaemon the app calls over XPC to create _harbor, adopt docks and apply seaworthiness settings.
        .executableTarget(name: "harbor-helper", dependencies: ["HarborHelperCore"]),
        // The SwiftUI screens, shared by the app and the screenshot tool.
        .target(
            name: "HarborUI",
            dependencies: ["HarborKit"]
        ),
        .executableTarget(
            name: "SnugHarbor",
            dependencies: [
                "HarborUI",
                .product(name: "Sparkle", package: "Sparkle"),
            ],
            linkerSettings: [.unsafeFlags(["-Xlinker", "-rpath", "-Xlinker", "@executable_path/../Frameworks"])]
        ),
        // A stateful fake harbord that serves the admin API from fixtures.
        .target(
            name: "HarborMock",
            dependencies: [
                "HarborAPI",
                "HarborHTTP",
                .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
                .product(name: "HTTPTypes", package: "swift-http-types"),
            ],
            resources: [.copy("Fixtures")]
        ),
        .executableTarget(
            name: "harbor-mock",
            dependencies: ["HarborMock"]
        ),
        // Renders each screen against the mock to PNG files.
        .executableTarget(
            name: "harbor-snapshots",
            dependencies: ["HarborUI", "HarborMock"]
        ),
        .testTarget(name: "HarborAPITests", dependencies: ["HarborAPI", "HarborHTTP", "HarborMock"]),
        .testTarget(name: "HarborKitTests", dependencies: ["HarborKit", "HarborMock"]),
        .testTarget(name: "HarborHelperTests", dependencies: ["HarborHelperCore", "HarborKit"]),
    ]
)
