import HarborAPI
import HarborKit
import SwiftUI

/// Space per drive: what Snug Harbor uses, the peak during a restock, the reserve, and drives that could be added.
struct StorageView: View {
    var env: AppEnvironment
    private var store: HarborStore { env.store }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                if let totals = store.storage?.totals {
                    HStack(spacing: 24) {
                        Figure(title: "Snug Harbor uses", value: Format.bytes(totals.restockUsedBytes))
                        Figure(title: "Free on Snug Harbor drives", value: Format.bytes(totals.freeBytes))
                        Figure(title: "Total capacity", value: Format.bytes(totals.capacityBytes))
                    }
                }
                ForEach(store.volumes) { volume in
                    VolumeCard(volume: volume, usage: store.storage?.volumes.first { $0.volumeId == volume.id }, store: store)
                }
            }
            .padding(20)
        }
    }
}

struct VolumeCard: View {
    var volume: Schemas.Volume
    var usage: Schemas.VolumeUsage?
    var store: HarborStore

    var body: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    Image(systemName: volume.kind == ._internal ? "internaldrive.fill" : "externaldrive.fill")
                    Text(volume.name).font(.headline)
                    Text("\(volume.filesystem) · \(Format.bytes(volume.capacityBytes))").foregroundStyle(.secondary)
                    if volume.primary { FitBadge(label: "Primary", color: .blue) }
                    if volume.holdsModels { FitBadge(label: "AI models", color: .pink) }
                    if volume.state != .online { FitBadge(label: volume.state.rawValue.capitalized, color: .orange) }
                    Spacer()
                    if let usage { FitBadge(label: usage.fit.label, color: usage.fit.color) }
                }
                let other = max(0, volume.capacityBytes - volume.freeBytes - volume.restockUsedBytes)
                SegmentBar(segments: [
                    .init(label: "Other files", bytes: other, color: .gray),
                    .init(label: "Snug Harbor", bytes: volume.restockUsedBytes, color: .blue),
                    .init(label: "Peak during restock", bytes: max(0, (usage?.peakBytes ?? 0) - volume.restockUsedBytes), color: .purple, striped: true),
                    .init(label: "Reserve", bytes: volume.reserveBytes, color: .orange, striped: true),
                ], total: volume.capacityBytes, height: 16)
                HStack(spacing: 24) {
                    Figure(title: "Snug Harbor uses", value: Format.bytes(volume.restockUsedBytes), detail: "\(volume.entryCount) items")
                    Figure(title: "Free", value: Format.bytes(volume.freeBytes))
                    Figure(title: "Reserve", value: Format.bytes(volume.reserveBytes))
                    if let usage {
                        Figure(title: "Peak", value: Format.bytes(usage.peakBytes))
                        Figure(title: "Headroom", value: Format.signedBytes(usage.headroomBytes), emphasis: usage.headroomBytes < 0 ? .red : nil)
                    }
                }
                if let usage, !usage.byCategory.isEmpty {
                    HStack(spacing: 12) {
                        ForEach(usage.byCategory.sorted { $0.bytes > $1.bytes }.prefix(6)) { category in
                            LegendItem(label: "\(Format.category(category.category)) \(Format.bytes(category.bytes))", color: categoryColor(category.category))
                        }
                    }
                }
                if !volume.issues.isEmpty {
                    ForEach(volume.issues, id: \.self) { issue in
                        Label(issueText(issue), systemImage: "exclamationmark.triangle").foregroundStyle(.orange).font(.callout)
                    }
                }
                HStack {
                    Spacer()
                    if !volume.adopted {
                        Button("Use for Snug Harbor") { Task { await store.adoptVolume(volume, primary: false) } }
                            .disabled(volume.issues.contains(.unsupportedFilesystem))
                    } else if !volume.primary {
                        Button("Make primary") { Task { await store.setPrimaryVolume(volume) } }
                    }
                }
                .controlSize(.small)
            }
            .padding(4)
        }
    }

    private func issueText(_ issue: Schemas.Volume.IssuesPayloadPayload) -> String {
        switch issue {
        case .unsupportedFilesystem: "\(volume.filesystem) can't hold Snug Harbor's files. Erase it as APFS in Disk Utility first."
        case .ownershipDisabled: "Ownership is ignored on this drive. Snug Harbor will turn it on when you use it."
        case .notPrepared: "Not prepared for Snug Harbor yet. Snug Harbor will prepare it when you use it."
        case .readonly: "The drive is read-only."
        case .lowSpace: "Running low on space."
        case .slow: "This drive is slow; maps and search may be sluggish."
        }
    }
}

/// Turns LAN sharing on or off, and shows the address and QR code other devices use.
struct SharingView: View {
    var store: HarborStore
    @State private var offlineMinutes = 10

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                if let lan = store.lan {
                    toggle(lan)
                    if lan.sharing { addresses(lan) }
                }
                if let settings = store.lanSettings { autoSettings(settings) }
                interfaces
                if let settings = store.lanSettings { fixedAddress(settings) }
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func toggle(_ lan: Schemas.LanState) -> some View {
        GroupBox {
            HStack(alignment: .center) {
                Image(systemName: lan.sharing ? "wifi.router.fill" : "wifi.router")
                    .font(.largeTitle).foregroundStyle(lan.sharing ? .green : .secondary)
                VStack(alignment: .leading, spacing: 2) {
                    Text(lan.sharing ? "Sharing on your local network" : "Only this Mac can use Snug Harbor").font(.headline)
                    Text(sharingDetail(lan)).foregroundStyle(.secondary)
                }
                Spacer()
                Toggle("Share on local network", isOn: Binding(
                    get: { lan.sharing },
                    set: { on in Task { await store.setSharing(on) } }
                ))
                .toggleStyle(.switch)
                .labelsHidden()
            }
            .padding(6)
        }
    }

    private func sharingDetail(_ lan: Schemas.LanState) -> String {
        guard lan.sharing else { return "Turn sharing on so phones, tablets and laptops on your network can reach your stock." }
        var parts: [String] = []
        if lan.enabledBy == .auto {
            parts.append(store.lanSettings?.shareMode == .outage
                ? "Turned on automatically when the internet went down" : "Turned on automatically on your home network")
        }
        if let at = lan.enabledAt { parts.append("since \(Format.relative(at))") }
        parts.append(lan.activeClients == 1 ? "1 device connected" : "\(lan.activeClients) devices connected")
        return parts.joined(separator: " · ")
    }

    private func addresses(_ lan: Schemas.LanState) -> some View {
        let share = ShareAddresses(lan)
        return HStack(alignment: .top, spacing: 24) {
            VStack(alignment: .leading, spacing: 10) {
                Text("Open on any device").font(.headline)
                if let bonjour = share.bonjour {
                    AddressRow(title: "Name", url: bonjour)
                    if lan.bonjour.conflict == true {
                        Text("Another device already uses harbor.local, so this Mac is \(lan.bonjour.name).local.")
                            .font(.caption).foregroundStyle(.orange)
                    }
                }
                ForEach(share.ip, id: \.self) { AddressRow(title: "Address", url: $0) }
                Text("Some Android phones can't open .local names; use the address or scan the code.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            if let target = share.qrTarget {
                VStack {
                    QRCodeView(text: target).frame(width: 160, height: 160)
                    Text(target).font(.caption.monospaced()).foregroundStyle(.secondary)
                }
            }
        }
    }

    private func autoSettings(_ settings: Schemas.LanSettings) -> some View {
        GroupBox("Share on the network") {
            VStack(alignment: .leading, spacing: 10) {
                Picker("Share on the network", selection: Binding(
                    get: { settings.shareMode },
                    set: { value in Task { await store.updateLanSettings(.init(shareMode: value)) } }
                )) {
                    Text("Always on home networks").tag(Schemas.ShareMode.home)
                    Text("Only during an outage").tag(Schemas.ShareMode.outage)
                    Text("Off").tag(Schemas.ShareMode.off)
                }
                .pickerStyle(.radioGroup)
                .labelsHidden()
                Text(shareModeDetail(settings.shareMode)).font(.caption).foregroundStyle(.secondary)
                homeNetwork
                if settings.shareMode == .outage {
                    Stepper(value: Binding(
                        get: { settings.offlineMinutes },
                        set: { value in Task { await store.updateLanSettings(.init(offlineMinutes: value)) } }
                    ), in: 1...120) {
                        Text("After \(settings.offlineMinutes) minutes offline")
                    }
                    Toggle("Turn it off again when the internet comes back", isOn: Binding(
                        get: { settings.autoDisable },
                        set: { value in Task { await store.updateLanSettings(.init(autoDisable: value)) } }
                    ))
                }
                LabeledContent("Name on the network", value: "\(settings.bonjourName).local")
                LabeledContent("Port", value: String(settings.port))
            }
            .padding(6)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func shareModeDetail(_ mode: Schemas.ShareMode) -> String {
        switch mode {
        case .home:
            "Movies, music and your stock are on the network whenever this Mac is on a home network. If you turn "
                + "sharing off, it stays off on this network until you turn it back on."
        case .outage:
            "Sharing turns on by itself on a home network once the internet has been down for a while."
        case .off:
            "Sharing only turns on when you switch it on."
        }
    }

    /// Automatic sharing only happens on networks the user marks as home.
    @ViewBuilder
    private var homeNetwork: some View {
        if let network = store.lan?.network?.value1 {
            Toggle("This is my home network", isOn: Binding(
                get: { network.home },
                set: { value in Task { await store.setHomeNetwork(value) } }
            ))
            Text(network.home
                ? "Sharing can turn on by itself on this network (router \(network.routerIpv4), \(network.subnet))."
                : "Sharing only turns on by itself on networks you mark as home. You can always turn it on by hand.")
                .font(.caption).foregroundStyle(.secondary)
        } else {
            Text("Snug Harbor can't identify this network yet, so sharing won't turn on by itself. You can still turn it on by hand.")
                .font(.caption).foregroundStyle(.secondary)
        }
    }

    /// Whether the router reserves this Mac's address; harbord records the confirmation.
    private func fixedAddress(_ settings: Schemas.LanSettings) -> some View {
        let current = store.lan?.interfaces.compactMap(\.ipv4).first
        let confirmed = settings.fixedAddressConfirmed ? settings.fixedAddressIpv4 : nil
        return VStack(alignment: .leading, spacing: 4) {
            Text("Fixed address").font(.headline)
            HStack(alignment: .firstTextBaseline) {
                if let confirmed, confirmed == current {
                    Text("Your router reserves \(confirmed) for this Mac.").foregroundStyle(.secondary)
                    Spacer()
                    Button("Forget") { Task { await store.updateLanSettings(.init(fixedAddressConfirmed: false)) } }
                } else {
                    Text(confirmed.map { "This Mac's address changed from \($0) since you confirmed the reservation." }
                        ?? "Reserve this Mac's address in your router's DHCP settings so devices can always find it.")
                        .foregroundStyle(confirmed == nil ? Color.secondary : Color.orange)
                    Spacer()
                    Button(current.map { "I've reserved \($0)" } ?? "I've reserved it") {
                        Task { await store.updateLanSettings(.init(fixedAddressConfirmed: true)) }
                    }
                    .disabled(current == nil)
                }
            }
        }
    }

    @ViewBuilder
    private var interfaces: some View {
        if let lan = store.lan, !lan.interfaces.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                Text("Network connections").font(.headline)
                ForEach(lan.interfaces) { interface in
                    HStack {
                        Image(systemName: interface.kind == .wifi ? "wifi" : "cable.connector")
                        Text(interface.name)
                        Text(interface.ipv4 ?? "No IPv4 address").foregroundStyle(.secondary)
                    }
                }
                if lan.interfaces.contains(where: { $0.kind == .wifi }) && !lan.interfaces.contains(where: { $0.kind == .ethernet }) {
                    Text("Ethernet is more reliable than Wi-Fi for a server.").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
    }
}

struct AddressRow: View {
    var title: String
    var url: String

    var body: some View {
        HStack {
            Text(title).foregroundStyle(.secondary).frame(width: 60, alignment: .leading)
            if let link = URL(string: url) {
                Link(url, destination: link).font(.body.monospaced())
            } else {
                Text(url).font(.body.monospaced())
            }
            Button("Copy", systemImage: "doc.on.doc") {
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(url, forType: .string)
            }
            .labelStyle(.iconOnly).buttonStyle(.borderless)
        }
    }
}

/// The offline-readiness check: quick and full runs, and the drill that disconnects and checks everything offline.
struct ReadinessView: View {
    var store: HarborStore

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 16) {
                Text("Checks that everything you've stocked works with no internet: services start, pages, maps and search load, and other devices can connect.")
                    .foregroundStyle(.secondary)
                HStack {
                    Button("Quick check") { Task { await store.runReadiness(.quick) } }
                    Button("Full check") { Task { await store.runReadiness(.full) } }
                    Button("Offline drill…") { Task { await store.runReadiness(.offlineDrill) } }
                        .help("Snug Harbor asks you to unplug the internet, then checks everything from this Mac and the network.")
                }
                .disabled(store.readiness?.running != nil)
                if let running = store.readiness?.running { runningCard(running) }
                ForEach(finishedRuns) { run in
                    RunSection(run: run)
                }
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var finishedRuns: [Schemas.ReadinessRun] {
        [store.readiness?.offlineDrill, store.readiness?.full, store.readiness?.quick].compactMap { $0 }
            .filter { $0.id != store.readiness?.running?.id }
    }

    private func runningCard(_ run: Schemas.ReadinessRun) -> some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    ProgressView().controlSize(.small)
                    Text("\(Format.readinessLevel(run.level)) running").font(.headline)
                    Spacer()
                    Button("Cancel") { Task { await store.cancelReadiness(run) } }
                }
                if let prompt = run.prompt {
                    Text(prompt)
                }
                if run.state == .waitingForUser {
                    Button("Continue") { Task { await store.continueReadiness(run) } }
                        .buttonStyle(.borderedProminent)
                }
                Text("\(run.checks.count) checks so far").font(.caption).foregroundStyle(.secondary)
            }
            .padding(4)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

struct RunSection: View {
    var run: Schemas.ReadinessRun

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text(Format.readinessLevel(run.level)).font(.headline)
                Text(Format.relative(run.finishedAt ?? run.startedAt)).foregroundStyle(.secondary)
                Spacer()
                Text("\(run.summary.pass) passed · \(run.summary.warn) warnings · \(run.summary.fail) failed")
                    .foregroundStyle(run.summary.fail > 0 ? .red : run.summary.warn > 0 ? .orange : .green)
            }
            ForEach(groups, id: \.0) { group, checks in
                VStack(alignment: .leading, spacing: 4) {
                    Text(Format.readinessGroup(group)).font(.subheadline.bold()).foregroundStyle(.secondary)
                    ForEach(checks) { check in
                        HStack(alignment: .firstTextBaseline) {
                            Image(systemName: check.result.symbol).foregroundStyle(check.result.color)
                            VStack(alignment: .leading, spacing: 1) {
                                Text(check.title)
                                if let message = check.message, check.result != .pass {
                                    Text(message).font(.caption).foregroundStyle(.secondary)
                                }
                                if let fix = check.fix, check.result != .pass {
                                    Text(fix).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled)
                                }
                            }
                        }
                    }
                }
            }
        }
        .padding(12)
        .background(.quaternary.opacity(0.35), in: RoundedRectangle(cornerRadius: 10))
    }

    private var groups: [(Schemas.ReadinessCheck.GroupPayload, [Schemas.ReadinessCheck])] {
        var order: [Schemas.ReadinessCheck.GroupPayload] = []
        var byGroup: [Schemas.ReadinessCheck.GroupPayload: [Schemas.ReadinessCheck]] = [:]
        for check in run.checks {
            if byGroup[check.group] == nil { order.append(check.group) }
            byGroup[check.group, default: []].append(check)
        }
        return order.map { ($0, byGroup[$0]!) }
    }
}
