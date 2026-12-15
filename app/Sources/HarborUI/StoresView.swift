import HarborAPI
import HarborKit
import SwiftUI

/// What's stowed, how fresh it is, its schedule, and actions that change it.
struct StoresView: View {
    var env: AppEnvironment
    @State private var editing: Schemas.StoreEntry?
    private var store: HarborStore { env.store }

    var body: some View {
        List {
            ForEach(groups, id: \.0) { category, entries in
                Section(Format.category(category)) {
                    ForEach(entries) { entry in
                        StoresRow(env: env, entry: entry) { editing = entry }
                    }
                }
            }
        }
        .overlay {
            if store.stores.isEmpty {
                ContentUnavailableView {
                    Label("Nothing stowed yet", systemImage: "shippingbox")
                } description: {
                    Text("Pick items or a loadout from the manifest. You'll see how much space they need before anything downloads.")
                } actions: {
                    Button("Open manifest") { env.screen = .manifest }
                }
            }
        }
        .sheet(item: $editing) { entry in
            ScheduleEditor(entry: entry) { schedule in
                editing = nil
                Task { await store.setSchedule(entry, schedule) }
            } onCancel: {
                editing = nil
            }
        }
    }

    private var groups: [(Schemas.CatalogCategory, [Schemas.StoreEntry])] {
        Dictionary(grouping: store.stores, by: \.category)
            .map { ($0.key, $0.value.sorted { $0.title < $1.title }) }
            .sorted { Format.category($0.0) < Format.category($1.0) }
    }
}

struct StoresRow: View {
    var env: AppEnvironment
    var entry: Schemas.StoreEntry
    var onEditSchedule: () -> Void
    private var store: HarborStore { env.store }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            StatusDot(color: entry.stateColor).padding(.top, 6)
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(entry.label ?? entry.title).font(.headline)
                    Text(entry.variant).foregroundStyle(.secondary)
                    if entry.retired { FitBadge(label: "Retired", color: .orange) }
                }
                HStack(spacing: 10) {
                    Text(Format.storeState(entry))
                    if let version = entry.version { Text(version) }
                    if let bytes = entry.bytes { Text(Format.bytes(bytes)) }
                    Text(store.dock(id: entry.dockId)?.name ?? "")
                }
                .font(.callout).foregroundStyle(.secondary)
                HStack(spacing: 10) {
                    Label(Format.schedule(entry.schedule), systemImage: entry.schedule.paused ? "pause.circle" : "calendar")
                    if let last = entry.lastResuppliedAt { Text("Resupplied \(Format.relative(last))") }
                    if let next = entry.nextCheckAt, !entry.schedule.paused { Text("Next check \(Format.relative(next))") }
                }
                .font(.caption).foregroundStyle(.tertiary)
                if let job = store.job(for: entry), job.state == .running {
                    ProgressView(value: job.progress.fraction ?? 0).frame(maxWidth: 320)
                }
                if entry.state == .failed, let error = entry.lastError {
                    Text(error.detail ?? error.title).font(.caption).foregroundStyle(.red)
                }
            }
            Spacer()
            HStack {
                Button("Resupply now") { Task { await store.resupplyNow(entry) } }
                    .disabled(entry.currentJobId != nil || entry.state == .removing)
                Menu {
                    Button("Edit schedule…", action: onEditSchedule)
                    Button(entry.schedule.paused ? "Resume schedule" : "Pause schedule") {
                        Task { await store.setPaused(entry, !entry.schedule.paused) }
                    }
                    if let item = env.manifest.supply(id: entry.supplyId), item.variants.count > 1 {
                        Menu("Change variant") {
                            ForEach(item.variants.filter { $0.id != entry.variant }) { variant in
                                Button("\(variant.title) · \(Format.bytes(variant.approxBytes))") {
                                    env.review(ManifestModel.variantRequest(entry, variant: variant.id))
                                }
                            }
                        }
                    }
                    let others = store.docks.filter { $0.adopted && $0.id != entry.dockId }
                    if !others.isEmpty {
                        Menu("Move to") {
                            ForEach(others) { dock in
                                Button(dock.name) { env.review(ManifestModel.moveRequest(entry, to: dock.id)) }
                            }
                        }
                    }
                    if entry.state == .ready, let path = entry.portalPath, let base = store.lan?.urls.first, let url = URL(string: base + path) {
                        Link("Open in browser", destination: url)
                    }
                    Divider()
                    Button("Remove…", role: .destructive) { env.review(ManifestModel.removalRequest([entry])) }
                } label: {
                    Image(systemName: "ellipsis.circle")
                }
                .menuStyle(.borderlessButton)
                .fixedSize()
            }
            .controlSize(.small)
        }
        .padding(.vertical, 4)
        .contextMenu {
            Button("Resupply now") { Task { await store.resupplyNow(entry) } }
            Button("Edit schedule…", action: onEditSchedule)
        }
    }
}

/// Edits one entry's resupply schedule; "Use manifest default" clears the user's override.
struct ScheduleEditor: View {
    enum Kind: String, CaseIterable, Identifiable {
        case onRelease, interval, manual
        var id: String { rawValue }
        var title: String {
            switch self {
            case .onRelease: "When a new version comes out"
            case .interval: "On a fixed schedule"
            case .manual: "Only when I ask"
            }
        }
    }

    static let checkPresets = ["PT6H", "P1D", "P7D"]
    static let everyPresets = ["P1D", "P7D", "P14D", "P1M", "P3M", "P6M"]

    var entry: Schemas.StoreEntry
    var onSave: (Schemas.CatalogSchedule?) -> Void
    var onCancel: () -> Void

    @State private var kind: Kind
    @State private var checkEvery: String
    @State private var every: String
    @State private var useWindow: Bool
    @State private var windowStart: String
    @State private var windowEnd: String

    init(entry: Schemas.StoreEntry, onSave: @escaping (Schemas.CatalogSchedule?) -> Void, onCancel: @escaping () -> Void) {
        self.entry = entry
        self.onSave = onSave
        self.onCancel = onCancel
        let schedule = entry.schedule
        let kind: Kind = switch schedule.kind {
        case .onRelease: .onRelease
        case .interval: .interval
        case .manual: .manual
        }
        _kind = State(initialValue: kind)
        _checkEvery = State(initialValue: schedule.checkEvery ?? "P1D")
        _every = State(initialValue: schedule.every ?? "P1M")
        _useWindow = State(initialValue: schedule.window != nil)
        _windowStart = State(initialValue: schedule.window?.start ?? "01:00")
        _windowEnd = State(initialValue: schedule.window?.end ?? "06:00")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Snug Harbor schedule for \(entry.title)").font(.headline)
            Text(entry.schedule.source == .manifest ? "Using the manifest's default." : "You changed this from the manifest's default.")
                .font(.caption).foregroundStyle(.secondary)
            Picker("Resupply", selection: $kind) {
                ForEach(Kind.allCases) { Text($0.title).tag($0) }
            }
            .pickerStyle(.radioGroup)
            switch kind {
            case .onRelease:
                Picker("Check for new versions", selection: $checkEvery) {
                    ForEach(Self.options(Self.checkPresets, current: checkEvery), id: \.self) { Text(ISODuration.everyPhrase($0)).tag($0) }
                }
            case .interval:
                Picker("Download a fresh copy", selection: $every) {
                    ForEach(Self.options(Self.everyPresets, current: every), id: \.self) { Text(ISODuration.everyPhrase($0)).tag($0) }
                }
            case .manual:
                Text("Snug Harbor only runs when you choose Resupply now.").foregroundStyle(.secondary)
            }
            if kind != .manual {
                Toggle("Only download between", isOn: $useWindow)
                if useWindow {
                    HStack {
                        TextField("Start", text: $windowStart).frame(width: 70)
                        Text("and")
                        TextField("End", text: $windowEnd).frame(width: 70)
                        Text("(24-hour, local time)").foregroundStyle(.secondary)
                    }
                    .textFieldStyle(.roundedBorder)
                }
            }
            HStack {
                Button("Use manifest default") { onSave(nil) }
                    .disabled(entry.schedule.source == .manifest)
                Spacer()
                Button("Cancel", action: onCancel).keyboardShortcut(.cancelAction)
                Button("Save") { onSave(schedule) }
                    .keyboardShortcut(.defaultAction)
                    .disabled(useWindow && !(Self.isTime(windowStart) && Self.isTime(windowEnd)))
            }
        }
        .padding(20)
        .frame(width: 460)
    }

    var schedule: Schemas.CatalogSchedule {
        let window = useWindow && kind != .manual ? Schemas.CatalogSchedule.WindowPayload(start: windowStart, end: windowEnd) : nil
        return switch kind {
        case .onRelease: .init(kind: .onRelease, checkEvery: checkEvery, window: window)
        case .interval: .init(kind: .interval, every: every, window: window)
        case .manual: .init(kind: .manual)
        }
    }

    static func options(_ presets: [String], current: String) -> [String] {
        presets.contains(current) ? presets : [current] + presets
    }

    static func isTime(_ text: String) -> Bool {
        let parts = text.split(separator: ":")
        guard parts.count == 2, let h = Int(parts[0]), let m = Int(parts[1]), parts[1].count == 2 else { return false }
        return (0..<24).contains(h) && (0..<60).contains(m)
    }
}
