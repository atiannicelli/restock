import AppKit
import HarborAPI
import HarborKit
import HarborUI
import Sparkle
import SwiftUI

@main
struct SnugHarborApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        MenuBarExtra {
            MenuBarContent(env: delegate.env) { screen in delegate.showMain(screen) }
        } label: {
            MenuBarLabel(store: delegate.env.store)
        }
        .menuBarExtraStyle(.window)
    }
}

private struct MenuBarLabel: View {
    var store: HarborStore

    var body: some View {
        Image(nsImage: HarborMark.image(badge: store.health.markBadge))
            .accessibilityLabel("Snug Harbor: \(store.healthSummary)")
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let env: AppEnvironment
    private var mainWindow: NSWindow?
    private var onboardingWindow: NSWindow?
    private var settingsWindow: NSWindow?

    override init() {
        let inBundle = Bundle.main.bundleURL.pathExtension == "app"
        let developing = ProcessInfo.processInfo.environment["HARBOR_ADMIN_SOCKET"] != nil
        let real = inBundle && !developing
        env = AppEnvironment(
            api: AdminAPI.client(),
            daemonService: real ? LaunchDaemonService() : FakeDaemonService(status: .enabled),
            helperService: real ? LaunchDaemonService(plistName: LaunchDaemonService.helperPlistName) : FakeDaemonService(status: .enabled),
            helper: real ? XPCPrivilegedHelper() : FakePrivilegedHelper(),
            updater: SparkleUpdater.make() ?? NoUpdater(),
            bundleProblem: real ? DaemonBundle(url: Bundle.main.bundleURL).problem : nil,
            jobProbe: real ? LaunchctlProbe() : FakeDaemonJobProbe()
        )
        super.init()
        env.openSettings = { [weak self] in self?.showSettings() }
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        observeOnboarding()
        Task { await env.start() }
    }

    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows: Bool) -> Bool {
        if !hasVisibleWindows { showMain(env.screen) }
        return true
    }

    func showMain(_ screen: Screen) {
        env.screen = screen
        let window = mainWindow ?? makeWindow(title: "Snug Harbor", size: NSSize(width: 1040, height: 720)) {
            MainWindow(env: self.env)
        }
        mainWindow = window
        present(window)
    }

    func showOnboarding() {
        let window = onboardingWindow ?? makeWindow(title: "Set up Snug Harbor", size: NSSize(width: 900, height: 660)) {
            OnboardingView(model: self.env.onboarding) { [weak self] in
                self?.env.showOnboarding = false
                self?.onboardingWindow?.close()
                self?.showMain(.status)
            }
        }
        if onboardingWindow == nil {
            // Closing setup early must let "Run setup again…" open it later.
            NotificationCenter.default.addObserver(forName: NSWindow.willCloseNotification, object: window, queue: .main) { [weak self] _ in
                MainActor.assumeIsolated { self?.env.showOnboarding = false }
            }
        }
        onboardingWindow = window
        present(window)
    }

    func showSettings() {
        let window = settingsWindow ?? makeWindow(
            title: "Snug Harbor Settings", size: NSSize(width: 520, height: 360), style: [.titled, .closable, .miniaturizable]
        ) {
            SettingsView(env: self.env)
        }
        settingsWindow = window
        present(window)
    }

    private func observeOnboarding() {
        withObservationTracking {
            _ = env.showOnboarding
        } onChange: { [weak self] in
            Task { @MainActor in
                guard let self else { return }
                if self.env.showOnboarding { self.showOnboarding() }
                self.observeOnboarding()
            }
        }
    }

    private func makeWindow<Content: View>(
        title: String, size: NSSize,
        style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
        @ViewBuilder content: () -> Content
    ) -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(origin: .zero, size: size),
            styleMask: style,
            backing: .buffered,
            defer: false
        )
        window.title = title
        window.isReleasedWhenClosed = false
        window.contentViewController = NSHostingController(rootView: content())
        window.setContentSize(size)
        window.center()
        return window
    }

    private func present(_ window: NSWindow) {
        NSApp.activate()
        window.makeKeyAndOrderFront(nil)
    }
}

/// Sparkle's standard updater, only when the app is bundled with a feed URL and public key.
@MainActor
final class SparkleUpdater: AppUpdater {
    private let controller: SPUStandardUpdaterController

    private init() {
        controller = SPUStandardUpdaterController(startingUpdater: true, updaterDelegate: nil, userDriverDelegate: nil)
    }

    static func make() -> SparkleUpdater? {
        let info = Bundle.main.infoDictionary ?? [:]
        guard Bundle.main.bundleURL.pathExtension == "app",
              let feed = info["SUFeedURL"] as? String, !feed.isEmpty,
              let key = info["SUPublicEDKey"] as? String, !key.isEmpty
        else { return nil }
        return SparkleUpdater()
    }

    var canCheckForUpdates: Bool { controller.updater.canCheckForUpdates }

    var automaticallyChecksForUpdates: Bool {
        get { controller.updater.automaticallyChecksForUpdates }
        set { controller.updater.automaticallyChecksForUpdates = newValue }
    }

    func checkForUpdates() {
        controller.checkForUpdates(nil)
    }
}
