// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "Restock",
    platforms: [.macOS("26.0")],
    products: [
        .executable(name: "Restock", targets: ["Restock"]),
        .executable(name: "restock-mock", targets: ["restock-mock"]),
        .executable(name: "restock-snapshots", targets: ["restock-snapshots"]),
        .executable(name: "restock-helper", targets: ["restock-helper"]),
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
            name: "RestockHTTP",
            dependencies: [.product(name: "HTTPTypes", package: "swift-http-types")]
        ),
        // The admin API client, generated from the bundled contract (see Scripts/update-openapi.sh).
        .target(
            name: "RestockAPI",
            dependencies: [
                "RestockHTTP",
                .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
                .product(name: "HTTPTypes", package: "swift-http-types"),
            ],
            plugins: [.plugin(name: "OpenAPIGenerator", package: "swift-openapi-generator")]
        ),
        // View models and app state, independent of SwiftUI views.
        .target(
            name: "RestockKit",
            dependencies: ["RestockAPI", "RestockHelperShared"]
        ),
        // The XPC protocol and code signing requirements shared by the app and restock-helper.
        .target(name: "RestockHelperShared"),
        // restock-helper's privileged actions and caller validation, with every system command behind a runner.
        .target(name: "RestockHelperCore", dependencies: ["RestockHelperShared"]),
        // The root LaunchDaemon the app calls over XPC to create _restock, adopt volumes and apply readiness settings.
        .executableTarget(name: "restock-helper", dependencies: ["RestockHelperCore"]),
        // The SwiftUI screens, shared by the app and the screenshot tool.
        .target(
            name: "RestockUI",
            dependencies: ["RestockKit"]
        ),
        .executableTarget(
            name: "Restock",
            dependencies: [
                "RestockUI",
                .product(name: "Sparkle", package: "Sparkle"),
            ],
            linkerSettings: [.unsafeFlags(["-Xlinker", "-rpath", "-Xlinker", "@executable_path/../Frameworks"])]
        ),
        // A stateful fake restockd that serves the admin API from fixtures.
        .target(
            name: "RestockMock",
            dependencies: [
                "RestockAPI",
                "RestockHTTP",
                .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
                .product(name: "HTTPTypes", package: "swift-http-types"),
            ],
            resources: [.copy("Fixtures")]
        ),
        .executableTarget(
            name: "restock-mock",
            dependencies: ["RestockMock"]
        ),
        // Renders each screen against the mock to PNG files.
        .executableTarget(
            name: "restock-snapshots",
            dependencies: ["RestockUI", "RestockMock"]
        ),
        .testTarget(name: "RestockAPITests", dependencies: ["RestockAPI", "RestockHTTP", "RestockMock"]),
        .testTarget(name: "RestockKitTests", dependencies: ["RestockKit", "RestockMock"]),
        .testTarget(name: "RestockHelperTests", dependencies: ["RestockHelperCore", "RestockKit"]),
    ]
)
