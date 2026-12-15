import HarborAPI
import HarborKit
import SwiftUI

/// The main window: a sidebar of screens, with the stow plan sheet on top when one is open.
public struct MainWindow: View {
    @Bindable var env: AppEnvironment

    public init(env: AppEnvironment) {
        self.env = env
    }

    public var body: some View {
        NavigationSplitView {
            List(Screen.allCases, selection: Binding($env.screen)) { screen in
                Label(screen.title, systemImage: screen.symbol)
                    .badge(badge(for: screen))
                    .tag(screen)
            }
            .navigationSplitViewColumnWidth(min: 180, ideal: 200)
        } detail: {
            ScreenView(env: env, screen: env.screen)
        }
        .sheet(item: stowPlanBinding) { model in
            StowPlanSheet(model: model) { env.closeStowPlan() }
        }
        .frame(minWidth: 900, minHeight: 600)
    }

    private var stowPlanBinding: Binding<StowPlanModel?> {
        Binding(get: { env.stowPlan }, set: { if $0 == nil { env.closeStowPlan() } })
    }

    private func badge(for screen: Screen) -> Int {
        switch screen {
        case .status: env.store.alerts.filter { $0.severity != .info }.count
        case .stores: env.store.stores.filter { $0.state == .failed }.count
        default: 0
        }
    }
}

extension Binding where Value == Screen {
    init(_ source: Binding<Screen>) where Value == Screen {
        self = source
    }
}

extension Binding {
    /// Lets a `List` selection of `Screen?` drive a non-optional value.
    init<T>(_ source: Binding<T>) where Value == T? {
        self.init(get: { source.wrappedValue }, set: { if let value = $0 { source.wrappedValue = value } })
    }
}

/// One screen's content, also used by the snapshot tool.
public struct ScreenView: View {
    var env: AppEnvironment
    var screen: Screen

    public init(env: AppEnvironment, screen: Screen) {
        self.env = env
        self.screen = screen
    }

    public var body: some View {
        Group {
            if case .unreachable = env.store.connection {
                ConnectionBanner(store: env.store, openSettings: env.openSettings)
            } else {
                switch screen {
                case .status: StatusView(env: env)
                case .manifest: ManifestView(env: env)
                case .stores: StoresView(env: env)
                case .storage: StorageView(env: env)
                case .sharing: SharingView(store: env.store)
                case .seaworthy: SeaworthyView(store: env.store)
                }
            }
        }
        .navigationTitle(screen.title)
        .safeAreaInset(edge: .top) {
            ErrorBanner(store: env.store).padding(.horizontal)
        }
    }
}
