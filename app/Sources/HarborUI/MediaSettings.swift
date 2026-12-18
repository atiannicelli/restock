import AppKit
import HarborAPI
import HarborKit
import SwiftUI

/// Settings › Media: Jellyfin's status, its drive and folders, the people who sign in, and version switches.
public struct MediaSettings: View {
    var env: AppEnvironment
    @State private var drive: String?
    @State private var newName = ""
    @State private var removing: Schemas.Person?
    @State private var confirmRollBack = false

    public init(env: AppEnvironment) {
        self.env = env
    }

    private var model: MediaModel { env.media }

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
                if model.isStowed {
                    server(status)
                    upgrades(status)
                    storage(status)
                    backups(status)
                    people
                } else {
                    notStowed
                }
            } else {
                ProgressView().frame(maxWidth: .infinity)
            }
        }
        .formStyle(.grouped)
        .task { await model.follow() }
        .sheet(isPresented: Binding(get: { model.credentials != nil }, set: { if !$0 { model.credentials = nil } })) {
            if let credentials = model.credentials {
                MediaCredentialsSheet(credentials: credentials, serverURL: model.serverURL, qrURL: model.qrURL) {
                    model.credentials = nil
                }
            }
        }
        .confirmationDialog(
            "Remove \(removing?.name ?? "")?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } })
        ) {
            Button("Remove", role: .destructive) {
                if let person = removing { Task { await model.remove(person) } }
            }
        } message: {
            Text("Their Jellyfin account is turned off, so they can't sign in. What they watched stays in Jellyfin.")
        }
        .confirmationDialog("Roll back Jellyfin?", isPresented: $confirmRollBack) {
            Button("Roll Back") { Task { await model.rollBack() } }
        } message: {
            Text(rollBackMessage)
        }
    }

    // MARK: Not stowed

    private var notStowed: some View {
        Section {
            Text("Jellyfin streams your films, TV, music and audiobooks to the Jellyfin apps on phones, tablets and TVs, and to any browser on your network. Everyone on the network can see your media.")
            if model.drives.isEmpty {
                Text("Snug Harbor has no drive to keep media on yet. Add one under Storage.").foregroundStyle(.secondary)
            } else {
                Picker("Keep media on", selection: $drive) {
                    ForEach(model.drives) { dock in
                        Text("\(dock.name) — \(Format.bytes(dock.freeBytes)) free").tag(Optional(dock.id))
                    }
                }
                if model.drives.first(where: { $0.id == drive })?.kind == ._internal {
                    Text("An external drive is better for media: films and music fill an internal disk quickly.")
                        .font(.callout).foregroundStyle(.secondary)
                }
            }
            HStack {
                Spacer()
                Button("Add Jellyfin…") { env.review(MediaModel.addRequest(dockId: drive)) }
                    .buttonStyle(.borderedProminent)
                    .disabled(model.drives.isEmpty)
            }
        } header: {
            Text("Movies, TV and music")
        }
        .onAppear { if drive == nil { drive = model.drives.first?.id } }
    }

    // MARK: Server

    private func server(_ status: Schemas.MediaStatus) -> some View {
        Section("Jellyfin") {
            LabeledContent("Status") {
                HStack(spacing: 6) {
                    StatusDot(color: status.state.color)
                    Text(Format.service(status.state))
                }
            }
            if let reason = status.stateReason {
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
                } else {
                    HStack {
                        ProgressView().controlSize(.small)
                        Text("Setting up Jellyfin…").foregroundStyle(.secondary)
                    }
                }
            } else if let admin = status.setup.adminUser {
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
        }
    }

    // MARK: Upgrades

    @ViewBuilder
    private func upgrades(_ status: Schemas.MediaStatus) -> some View {
        let pending = status.upgrade.pending
        let rolledBack = status.upgrade.rolledBack
        let backup = status.backup.flatMap { $0.canRollBack ? $0 : nil }
        if pending != nil || rolledBack != nil || backup != nil {
            Section("Versions") {
                if let pending {
                    Text("Jellyfin \(pending.to) is ready. It's a major version, so Snug Harbor waits for you before switching from \(pending.from). It backs up Jellyfin's data first, so you can go back.")
                    HStack {
                        Spacer()
                        Button("Switch to \(pending.to)") { Task { await model.approve(pending.to) } }
                    }
                }
                if let rolledBack {
                    Text("Jellyfin is back on \(rolledBack.to). Snug Harbor stays on it until you try \(rolledBack.from) again.")
                    HStack {
                        Spacer()
                        Button("Try \(rolledBack.from) Again") { Task { await model.approve(rolledBack.from) } }
                    }
                }
                if let backup {
                    LabeledContent("Backup", value: "Jellyfin \(backup.version), \(Format.relative(backup.at))")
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
        return "Snug Harbor puts back Jellyfin \(backup.version) and the data it had on \(backup.at.formatted(date: .abbreviated, time: .shortened)). Changes since then, such as what people watched, are lost."
    }

    // MARK: Storage

    @ViewBuilder
    private func storage(_ status: Schemas.MediaStatus) -> some View {
        Section("Media drive") {
            if let drive = status.drive {
                LabeledContent("Drive") {
                    HStack(spacing: 6) {
                        Text("\(drive.name) (\(drive.kind == ._internal ? "internal" : "external"))")
                        if !drive.online { FitBadge(label: "Offline", color: .orange) }
                    }
                }
                if let bytes = drive.mediaBytes {
                    let files = drive.mediaFiles.map { " in \($0.formatted()) files" } ?? ""
                    LabeledContent("Media", value: Format.bytes(bytes) + files)
                }
                LabeledContent("Free", value: "\(Format.bytes(drive.freeBytes)) of \(Format.bytes(drive.capacityBytes))")
            }
            if let suggested = model.suggestedDrive, let request = model.moveRequest(to: suggested.id) {
                VStack(alignment: .leading, spacing: 6) {
                    Text("Media takes a lot of room. \(suggested.name) can hold it instead of this Mac's internal disk. Files already in the media folders stay where they are; move them in Finder afterwards.")
                        .font(.callout).foregroundStyle(.secondary)
                    HStack {
                        Spacer()
                        Button("Move to \(suggested.name)…") { env.review(request) }
                    }
                }
            }
        }
        if !status.folders.isEmpty {
            Section {
                ForEach(status.folders) { folder in
                    LabeledContent(folder.library) {
                        Button("Show in Finder") {
                            NSWorkspace.shared.activateFileViewerSelecting([URL(fileURLWithPath: folder.path)])
                        }
                    }
                }
            } header: {
                Text("Folders")
            } footer: {
                Text("Add films, shows, music and audiobooks to these folders in Finder. Jellyfin picks them up on its own.")
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: Backups

    @ViewBuilder
    private func backups(_ status: Schemas.MediaStatus) -> some View {
        if let tm = status.timeMachine {
            Section("Backups") {
                if tm.state == .ok {
                    Label(
                        tm.latestBackup.map { "Time Machine last backed up \(Format.relative($0))." } ?? "Time Machine backs up your media.",
                        systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green)
                } else {
                    Label(tm.message, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    Text("Snug Harbor doesn't back up media itself. Time Machine keeps a copy of your media and of Jellyfin's accounts and watch logbook.")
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

    // MARK: People

    private var people: some View {
        Section {
            ForEach(model.people) { person in
                HStack {
                    VStack(alignment: .leading) {
                        Text(person.name)
                        if let account = person.accounts.jellyfin, account.username != person.name {
                            Text("Jellyfin: \(account.username)").font(.caption).foregroundStyle(.secondary)
                        }
                        if let account = person.accounts.immich {
                            Text("Immich: \(account.username)").font(.caption).foregroundStyle(.secondary)
                        }
                        if let account = person.accounts.kolibri {
                            Text("Kolibri: \(account.username)").font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    Button("New Password") { Task { await model.resetPassword(person) } }
                    Button("Remove…") { removing = person }
                }
                .disabled(model.isBusy)
            }
            HStack {
                TextField("Name", text: $newName, prompt: Text("Name"))
                    .labelsHidden()
                    .onSubmit(add)
                Button("Add Person", action: add)
                    .disabled(newName.trimmingCharacters(in: .whitespaces).isEmpty || model.isBusy || model.status?.setup.done != true)
            }
        } header: {
            Text("People")
        } footer: {
            Text("Each person gets their own Jellyfin account, so Jellyfin remembers where they are in a film or show, their own Immich account for their photos when Immich is stowed, and their own Kolibri learner account when Kolibri channels are stowed. Anyone on the network can also sign in to Jellyfin as \(model.status?.setup.householdUser ?? "Household") and leave the password empty.")
                .font(.callout).foregroundStyle(.secondary)
        }
    }

    private func add() {
        let name = newName
        Task {
            if await model.addPerson(name) { newName = "" }
        }
    }
}

/// A new password, shown once, with the address to sign in at.
public struct MediaCredentialsSheet: View {
    var credentials: Schemas.PersonCredentials
    var serverURL: String?
    var qrURL: String?
    var done: () -> Void

    public init(credentials: Schemas.PersonCredentials, serverURL: String?, qrURL: String?, done: @escaping () -> Void) {
        self.credentials = credentials
        self.serverURL = serverURL
        self.qrURL = qrURL
        self.done = done
    }

    private var username: String { credentials.person.accounts.jellyfin?.username ?? credentials.person.name }

    public var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("\(credentials.person.name)'s Jellyfin account").font(.title2.bold())
            Text("Snug Harbor shows this password only once. Give it to \(credentials.person.name) now; you can set a new one later.")
                .foregroundStyle(.secondary)
            HStack(alignment: .top, spacing: 20) {
                Grid(alignment: .leading, verticalSpacing: 8) {
                    if let serverURL {
                        GridRow {
                            Text("Server").foregroundStyle(.secondary)
                            Text(serverURL).textSelection(.enabled)
                        }
                    }
                    if let qrURL, qrURL != serverURL {
                        GridRow {
                            Text("or").foregroundStyle(.secondary)
                            Text(qrURL).textSelection(.enabled)
                        }
                    }
                    GridRow {
                        Text("Username").foregroundStyle(.secondary)
                        Text(username).textSelection(.enabled)
                    }
                    if let immich = credentials.person.accounts.immich {
                        GridRow {
                            Text("Immich email").foregroundStyle(.secondary)
                            Text(immich.username).textSelection(.enabled)
                        }
                    }
                    if let kolibri = credentials.person.accounts.kolibri {
                        GridRow {
                            Text("Kolibri username").foregroundStyle(.secondary)
                            Text(kolibri.username).textSelection(.enabled)
                        }
                    }
                    GridRow {
                        Text("Password").foregroundStyle(.secondary)
                        HStack {
                            Text(credentials.password).font(.body.monospaced()).textSelection(.enabled)
                            Button {
                                NSPasteboard.general.clearContents()
                                NSPasteboard.general.setString(credentials.password, forType: .string)
                            } label: {
                                Image(systemName: "doc.on.doc")
                            }
                            .buttonStyle(.borderless)
                            .help("Copy the password")
                        }
                    }
                }
                Spacer()
                if let qrURL {
                    VStack(spacing: 6) {
                        QRCodeView(text: qrURL).frame(width: 120, height: 120)
                        Text("Scan to open Jellyfin").font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            Text(credentials.person.accounts.immich == nil
                ? "In a Jellyfin app, enter the server address, then the username and password."
                : "In a Jellyfin app, enter the server address, then the username and password. In the Immich app, enter the Photos address from Settings › Photos, then the Immich email and the same password.")
                .font(.callout).foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Done", action: done).keyboardShortcut(.defaultAction)
            }
        }
        .padding(24)
        .frame(width: 480)
    }
}
