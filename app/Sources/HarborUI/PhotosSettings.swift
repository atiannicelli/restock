import AppKit
import HarborAPI
import HarborKit
import SwiftUI

/// Settings › Photos: Immich's status, Apple's container runtime, the photo library, version switches and backups.
/// The people who sign in are on the Media tab, which lists their Immich accounts too.
public struct PhotosSettings: View {
    var env: AppEnvironment
    @State private var drive: String?
    @State private var confirmRollBack = false

    public init(env: AppEnvironment) {
        self.env = env
    }

    private var model: PhotosModel { env.photos }

    public var body: some View {
        Form {
            if let error = model.lastError {
                Section {
                    HStack(alignment: .firstTextBaseline) {
                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                        Text(error).textSelection(.enabled)
                        Spacer()
                        Button("Dismiss") { model.lastError = nil }.buttonStyle(.borderless)
                    }
                }
            }
            if let status = model.status {
                if model.isStocked {
                    runtime(status)
                    server(status)
                    upgrades(status)
                    storage(status)
                    backups(status)
                } else {
                    notStocked
                }
            } else {
                ProgressView().frame(maxWidth: .infinity)
            }
        }
        .formStyle(.grouped)
        .task { await model.follow() }
        .confirmationDialog("Roll back Immich?", isPresented: $confirmRollBack) {
            Button("Roll Back") { Task { await model.rollBack() } }
        } message: {
            Text(rollBackMessage)
        }
    }

    // MARK: Not stocked

    private var notStocked: some View {
        Section {
            Text("Immich keeps your family's photos and videos on this Mac. The Immich apps back up phones over your home network, with faces, places and search that work offline.")
            Text("Immich runs in Apple's container runtime and needs about 6.3 GB of memory while it runs.")
                .font(.callout).foregroundStyle(.secondary)
            if env.media.drives.isEmpty {
                Text("Snug Harbor has no drive to keep photos on yet. Add one under Storage.").foregroundStyle(.secondary)
            } else {
                Picker("Keep photos on", selection: $drive) {
                    ForEach(env.media.drives) { volume in
                        Text("\(volume.name) — \(Format.bytes(volume.freeBytes)) free").tag(Optional(volume.id))
                    }
                }
            }
            HStack {
                Spacer()
                Button("Add Immich…") {
                    env.review(PhotosModel.addRequest(volumeId: drive))
                }
                .buttonStyle(.borderedProminent)
                .disabled(env.media.drives.isEmpty)
            }
        } header: {
            Text("Photos")
        }
        .onAppear { if drive == nil { drive = env.media.drives.first?.id } }
    }

    // MARK: Runtime

    @ViewBuilder
    private func runtime(_ status: Schemas.PhotosStatus) -> some View {
        if let action = model.runtimeAction {
            Section("Container runtime") {
                switch action {
                case .install(let version):
                    Text("Immich runs in Apple's container runtime, which isn't on this Mac yet. Snug Harbor stocked version \(version); installing it needs an administrator's approval.")
                    HStack {
                        Spacer()
                        Button("Install Container Runtime") { Task { await model.installRuntime() } }
                            .buttonStyle(.borderedProminent)
                    }
                case .update(let from, let to):
                    Text("Snug Harbor stocked version \(to) of Apple's container runtime; this Mac has \(from). Updating stops Photos for a minute.")
                    HStack {
                        Spacer()
                        Button("Update to \(to)") { Task { await model.installRuntime() } }
                    }
                case .waitForStock:
                    Text("Snug Harbor installs Apple's container runtime once it has downloaded it. Check Snug Harbor's progress on the Stock tab.")
                        .foregroundStyle(.secondary)
                }
            }
            .disabled(model.isBusy)
        }
    }

    // MARK: Server

    private func server(_ status: Schemas.PhotosStatus) -> some View {
        Section("Immich") {
            LabeledContent("Status") {
                HStack(spacing: 6) {
                    StatusDot(color: status.state.color)
                    Text(Format.service(status.state))
                }
            }
            if model.waitingForLogin {
                Label("Photos starts when you log in to this Mac. To start it without anyone logging in, turn on automatic login in System Settings › Users & Groups.", systemImage: "person.crop.circle.badge.clock")
                    .foregroundStyle(.orange)
            } else if let reason = status.stateReason {
                Text(reason).font(.callout).foregroundStyle(.secondary)
            }
            if let version = status.version { LabeledContent("Version", value: version) }
            if let url = model.serverURL {
                LabeledContent("Address") {
                    HStack {
                        Text(url).textSelection(.enabled)
                        if let web = model.webURL {
                            Button("Open") { NSWorkspace.shared.open(web) }
                        }
                    }
                }
            }
            if !status.setup.done {
                if let error = status.setup.error {
                    Label("Setup failed: \(error)", systemImage: "exclamationmark.triangle.fill")
                        .foregroundStyle(.orange)
                } else if status.state == .running || status.state == .starting {
                    HStack {
                        ProgressView().controlSize(.small)
                        Text("Setting up Immich…").foregroundStyle(.secondary)
                    }
                }
            } else if let admin = status.setup.adminEmail {
                LabeledContent("Administrator") {
                    HStack {
                        Text(admin)
                        if model.savedAdminPassword {
                            Label("Saved", systemImage: "checkmark").foregroundStyle(.green)
                        } else {
                            Button("Save Password to Keychain") { Task { await model.saveAdminPassword() } }
                        }
                    }
                }
            }
            LabeledContent("Search and faces") {
                if status.models {
                    Text("Work offline")
                } else {
                    HStack {
                        Text("Waiting for the models").foregroundStyle(.secondary)
                        Button("Stock Models") {
                            env.review(Schemas.PlanRequest(changes: [
                                .add(.init(op: .add, itemId: PhotosModel.modelsItem)),
                            ]))
                        }
                        .controlSize(.small)
                    }
                }
            }
            LabeledContent("Map", value: status.mapStyle != nil ? "Snug Harbor's offline map" : "Stock a map to see photos on one")
            LabeledContent("Memory", value: Format.bytes(status.memoryBytes))
        }
    }

    // MARK: Upgrades

    @ViewBuilder
    private func upgrades(_ status: Schemas.PhotosStatus) -> some View {
        let pending = status.upgrade.pending
        let rolledBack = status.upgrade.rolledBack
        let backup = status.backup.flatMap { $0.canRollBack ? $0 : nil }
        if pending != nil || rolledBack != nil || backup != nil {
            Section("Versions") {
                if let pending {
                    Text("Immich \(pending.to) is ready. It's a major version, so Snug Harbor waits for you before switching from \(pending.from). It backs up Immich's database first, so you can go back.")
                    HStack {
                        Spacer()
                        Button("Switch to \(pending.to)") { Task { await model.approve(pending.to) } }
                    }
                }
                if let rolledBack {
                    Text("Immich is back on \(rolledBack.to). Snug Harbor stays on it until you try \(rolledBack.from) again.")
                    HStack {
                        Spacer()
                        Button("Try \(rolledBack.from) Again") { Task { await model.approve(rolledBack.from) } }
                    }
                }
                if let backup {
                    LabeledContent("Backup", value: "Immich \(backup.version), \(Format.relative(backup.at))")
                    HStack {
                        Spacer()
                        Button("Roll Back to \(backup.version)…") { confirmRollBack = true }
                    }
                }
            }
        }
    }

    private var rollBackMessage: String {
        guard let backup = model.status?.backup else { return "" }
        return "Snug Harbor puts back Immich \(backup.version) and its database from \(backup.at.formatted(date: .abbreviated, time: .shortened)). Photos uploaded since then stay in the library, but Immich forgets them until it scans the library again."
    }

    // MARK: Storage

    @ViewBuilder
    private func storage(_ status: Schemas.PhotosStatus) -> some View {
        Section("Photo library") {
            if let drive = status.drive {
                LabeledContent("Drive") {
                    HStack(spacing: 6) {
                        Text(drive.name)
                        if !drive.online { FitBadge(label: "Offline", color: .orange) }
                    }
                }
                LabeledContent("Free", value: "\(Format.bytes(drive.freeBytes)) of \(Format.bytes(drive.capacityBytes))")
            }
            if let library = status.library {
                LabeledContent("Library") {
                    HStack {
                        if let bytes = status.libraryBytes { Text(Format.bytes(bytes)) }
                        Button("Show in Finder") {
                            NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: library)])
                        }
                    }
                }
            }
        }
    }

    // MARK: Backups

    @ViewBuilder
    private func backups(_ status: Schemas.PhotosStatus) -> some View {
        Section("Backups") {
            if let tm = status.timeMachine, tm.state == .ok {
                Label(
                    tm.latestBackup.map { "Time Machine last backed up \(Format.relative($0))." } ?? "Time Machine backs up your photos.",
                    systemImage: "checkmark.circle.fill")
                    .foregroundStyle(.green)
            } else {
                Label(status.timeMachine?.message ?? "Time Machine isn't backing up your photos.", systemImage: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange)
                Text("Photos backed up from phones may be the only copy. Snug Harbor doesn't back them up itself: set up Time Machine, or another backup, for the photo library and Immich's database.")
                    .font(.callout).foregroundStyle(.secondary)
                HStack {
                    Spacer()
                    Button("Open Time Machine Settings") {
                        if let url = URL(string: "x-apple.systempreferences:com.apple.Time-Machine-Settings.extension") {
                            NSWorkspace.shared.open(url)
                        }
                    }
                }
            }
        }
    }
}
