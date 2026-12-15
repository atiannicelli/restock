import AppKit
import Foundation
import HarborAPI
import HarborKit
import HarborMock
import HarborUI
import SwiftUI

// Renders the main screens against the frozen mock admin server to PNG files, or with --socket against a running
// harbord (read-only apart from a stow plan it discards).
// Usage: harbor-snapshots [--socket PATH] [output-dir]

@MainActor
struct Snapshotter {
    let output: URL
    var windows: [NSWindow] = []

    mutating func capture<V: View>(_ name: String, width: CGFloat, height: CGFloat? = nil, settle: Duration = .milliseconds(700), @ViewBuilder _ view: () -> V) async throws {
        let controller = NSHostingController(rootView: view().environment(\.colorScheme, .light))
        let window = NSWindow(
            contentRect: NSRect(x: -10_000, y: -10_000, width: width, height: height ?? 600),
            styleMask: [.borderless], backing: .buffered, defer: false)
        window.appearance = NSAppearance(named: .aqua)
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.contentViewController = controller
        window.setContentSize(NSSize(width: width, height: height ?? 600))
        window.orderBack(nil)
        let host: NSView = window.contentView!
        windows.append(window)
        try await Task.sleep(for: settle)
        if height == nil {
            let fitting = controller.view.fittingSize
            window.setContentSize(NSSize(width: width, height: fitting.height))
            try await Task.sleep(for: .milliseconds(300))
        }
        host.layoutSubtreeIfNeeded()
        guard let rep = host.bitmapImageRepForCachingDisplay(in: host.bounds) else { throw SnapshotError.render(name) }
        host.cacheDisplay(in: host.bounds, to: rep)
        guard let png = rep.representation(using: .png, properties: [:]) else { throw SnapshotError.render(name) }
        let url = output.appendingPathComponent("\(name).png")
        try png.write(to: url)
        print("wrote \(url.path)")
        window.orderOut(nil)
    }
}

/// The main window's layout with a plain sidebar: offscreen captures can't draw the Liquid Glass sidebar.
struct SnapshotWindow: View {
    var env: AppEnvironment

    var body: some View {
        HStack(spacing: 0) {
            VStack(alignment: .leading, spacing: 2) {
                ForEach(Screen.allCases) { screen in
                    Label(screen.title, systemImage: screen.symbol)
                        .padding(.horizontal, 10)
                        .padding(.vertical, 6)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(screen == env.screen ? Color.accentColor.opacity(0.18) : .clear, in: .rect(cornerRadius: 6))
                }
                Spacer()
            }
            .padding(10)
            .padding(.top, 28)
            .frame(width: 210)
            .background(Color(nsColor: .windowBackgroundColor).opacity(0.6))
            Divider()
            ScreenView(env: env, screen: env.screen)
        }
    }
}

/// The menu bar mark in every health state, on light and dark bars.
struct MarkStates: View {
    let states: [(String, HarborStore.Health)] = [
        ("OK", .ok), ("Busy", .busy), ("Attention", .attention), ("Unreachable", .unreachable), ("Offline sharing", .offlineSharing),
    ]

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach([false, true], id: \.self) { dark in
                HStack(spacing: 0) {
                    ForEach(states, id: \.0) { name, health in
                        HStack(spacing: 6) {
                            HarborMarkView(health: health)
                            Text(name).font(.system(size: 13))
                        }
                        .frame(width: 150, height: 24, alignment: .leading)
                        .padding(.leading, 10)
                    }
                }
                .foregroundStyle(dark ? Color.white : Color.black.opacity(0.85))
                .background(dark ? Color(white: 0.16) : Color(white: 0.965))
            }
        }
        .padding(12)
        .background(.white)
    }
}

enum SnapshotError: Error { case render(String), setup(String) }

@MainActor
func makeEnvironment(socket: String, daemon: DaemonStatus = .enabled) -> AppEnvironment {
    let defaults = UserDefaults(suiteName: "harbor-snapshots")!
    defaults.removePersistentDomain(forName: "harbor-snapshots")
    return AppEnvironment(
        api: AdminAPI.client(socketPath: socket),
        daemonService: FakeDaemonService(status: daemon),
        helperService: FakeDaemonService(status: daemon),
        helper: FakePrivilegedHelper(),
        updater: NoUpdater(),
        defaults: defaults,
        appVersion: "1")
}

let usRegion = Schemas.Region(id: "us", name: "United States", bbox: [-125, 24, -66, 50])
let internalDock = "0b6f3a52-6c1e-4f1d-9a77-2f1c3e5d7a10"
let storesDock = "6f1c2d4e-8b1a-4c3e-9d5f-0a1b2c3d4e5f"

@MainActor
func runLive(socket: String, output: URL) async throws {
    var snap = Snapshotter(output: output)
    let env = makeEnvironment(socket: socket)
    env.store.start()
    await env.store.refresh()
    await env.manifest.load()
    guard env.store.connection == .connected else { throw SnapshotError.setup("harbord not reachable at \(socket)") }
    try await Task.sleep(for: .seconds(1))

    for screen in [Screen.status, .stores, .manifest, .storage, .seaworthy, .sharing] {
        env.screen = screen
        try await snap.capture("live-\(screen.rawValue)", width: 1180, height: 800, settle: .seconds(2)) { SnapshotWindow(env: env) }
    }
    try await snap.capture("live-menu-bar", width: 340) { MenuBarContent(env: env) { _ in } }

    guard let loadout = env.manifest.loadouts.first(where: { $0.id == "pocket-128gb" }) ?? env.manifest.loadouts.first else {
        throw SnapshotError.setup("no loadouts in the manifest")
    }
    let region = Schemas.Region(id: "nantucket", name: "Nantucket town", bbox: [-70.115, 41.270, -70.085, 41.295])
    let dock = env.store.docks.first { $0.primary }?.id
    let stowPlan = StowPlanModel(store: env.store)
    await stowPlan.create(ManifestModel.loadoutRequest(loadout, region: region, dockId: dock))
    guard let made = stowPlan.stowPlan else { throw SnapshotError.setup("stow plan not created: \(String(describing: stowPlan.phase))") }
    print("stow_plan \(made.id) \(made.status.rawValue) fit \(made.fit.rawValue)")
    try await snap.capture("live-stow_plan", width: 860, height: 1400) { StowPlanSheet(model: stowPlan) {} }
    await stowPlan.discard()
    env.store.stop()
}

@MainActor
func run() async throws {
    var args = Array(CommandLine.arguments.dropFirst())
    var liveSocket: String?
    if let i = args.firstIndex(of: "--socket"), i + 1 < args.count {
        liveSocket = args[i + 1]
        args.removeSubrange(i...(i + 1))
    }
    let output = URL(fileURLWithPath: args.first ?? "snapshots", isDirectory: true)
    try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
    if let liveSocket {
        try await runLive(socket: liveSocket, output: output)
        return
    }
    var snap = Snapshotter(output: output)

    let pid = ProcessInfo.processInfo.processIdentifier
    let configuredSocket = "/tmp/harbor-snap-\(pid)-a.sock"
    let freshSocket = "/tmp/harbor-snap-\(pid)-b.sock"
    let (_, configuredServer) = try await MockAdminAPI.launch(socketPath: configuredSocket)
    let (_, freshServer) = try await MockAdminAPI.launch(socketPath: freshSocket, fresh: true)
    defer {
        configuredServer.stop()
        freshServer.stop()
    }

    // A configured server mid-resupply.
    let env = makeEnvironment(socket: configuredSocket)
    env.store.start()
    await env.store.refresh()
    await env.manifest.load()
    guard env.store.connection == .connected else { throw SnapshotError.setup("mock not reachable") }

    for screen in [Screen.status, .stores, .storage, .seaworthy] {
        env.screen = screen
        try await snap.capture("main-\(screen.rawValue)", width: 1180, height: 800) { SnapshotWindow(env: env) }
    }

    env.screen = .manifest
    try await snap.capture("main-manifest-loadouts", width: 1180, height: 800) { SnapshotWindow(env: env) }
    env.manifest.category = .reference
    for id in ["wikipedia-es", "wikivoyage-en", "protomaps-basemap", "ollama-gemma3"] {
        if let item = env.manifest.supply(id: id) { env.manifest.pick(item, region: env.manifest.needsRegion(item) ? usRegion : nil) }
    }
    env.manifest.targetDockId = storesDock
    try await snap.capture("main-manifest-items", width: 1180, height: 800) { SnapshotWindow(env: env) }
    env.manifest.clearPicks()

    await env.store.setSharing(true)
    try await Task.sleep(for: .milliseconds(300))
    env.screen = .sharing
    try await snap.capture("main-sharing", width: 1180, height: 800) { SnapshotWindow(env: env) }

    try await snap.capture("menu-bar", width: 340) { MenuBarContent(env: env) { _ in } }

    // Settings › Media with someone on the People list, and the password shown once after adding them.
    await env.media.load()
    await env.media.addPerson("Sam")
    let credentials = env.media.credentials
    env.media.credentials = nil
    try await snap.capture("settings-media", width: 560, height: 1250) { MediaSettings(env: env) }
    if let credentials {
        try await snap.capture("settings-media-person", width: 480) {
            MediaCredentialsSheet(credentials: credentials, serverURL: env.media.serverURL, qrURL: env.media.qrURL) {}
        }
    }
    // Settings › Photos before Immich is stowed.
    await env.photos.load()
    try await snap.capture("settings-photos", width: 560, height: 260) { PhotosSettings(env: env) }
    try await snap.capture("menu-bar-marks", width: 824, settle: .milliseconds(200)) { MarkStates() }

    // The stow plan sheet: a loadout that fits, and the same size loadout forced onto the boot drive.
    guard let archive = env.manifest.loadouts.first(where: { $0.id == "archive-8tb" }),
          let community = env.manifest.loadouts.first(where: { $0.id == "community-2tb" })
    else { throw SnapshotError.setup("loadouts missing") }
    let green = StowPlanModel(store: env.store)
    await green.create(ManifestModel.loadoutRequest(archive, region: usRegion, dockId: storesDock))
    try await snap.capture("stow_plan-green", width: 860, height: 1400) { StowPlanSheet(model: green) {} }
    await green.discard()

    let red = StowPlanModel(store: env.store)
    await red.create(ManifestModel.loadoutRequest(community, region: usRegion, dockId: internalDock))
    try await snap.capture("stow_plan-red", width: 860, height: 1400) { StowPlanSheet(model: red) {} }
    red.overrideChosen = true
    try await snap.capture("stow_plan-red-override", width: 860, height: 1400) { StowPlanSheet(model: red) {} }
    await red.discard()

    // First run: onboarding against an unconfigured server.
    let first = makeEnvironment(socket: freshSocket)
    first.store.start()
    await first.store.refresh()
    let onboarding = first.onboarding
    try await snap.capture("onboarding-welcome", width: 900, height: 660) { OnboardingView(model: onboarding) {} }
    onboarding.step = .checklist
    await onboarding.runChecks()
    try await snap.capture("onboarding-checklist", width: 900, height: 660) { OnboardingView(model: onboarding) {} }
    onboarding.step = .loadout
    await first.manifest.load()
    onboarding.loadoutDockId = first.store.docks.first { $0.primary }?.id ?? storesDock
    onboarding.selectedLoadoutId = onboarding.recommendedLoadoutId ?? "household-512gb"
    onboarding.region = usRegion
    try await snap.capture("onboarding-loadout", width: 900, height: 660) { OnboardingView(model: onboarding) {} }

    first.store.stop()
    env.store.stop()
}

let app = NSApplication.shared
app.setActivationPolicy(.accessory)
// Outside a bundle the app has the generic icon; use the real one so onboarding looks as it does in SnugHarbor.app.
let iconURL = URL(fileURLWithPath: #filePath)
    .deletingLastPathComponent().appendingPathComponent("../../../packaging/macos/AppIcon.iconset/icon_256x256@2x.png")
if let icon = NSImage(contentsOf: iconURL.standardizedFileURL) { app.applicationIconImage = icon }
Task { @MainActor in
    do {
        try await run()
        exit(0)
    } catch {
        FileHandle.standardError.write(Data("harbor-snapshots: \(error)\n".utf8))
        exit(1)
    }
}
app.run()
