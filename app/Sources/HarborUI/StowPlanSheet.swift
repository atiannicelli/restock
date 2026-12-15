import HarborAPI
import HarborKit
import SwiftUI

/// The stow plan, shown before anything is stowed: what it downloads, how much space it takes on each drive at
/// its peak, and whether it fits. A stow plan that doesn't fit is blocked until the user takes a suggestion or overrides.
public struct StowPlanSheet: View {
    @Bindable var model: StowPlanModel
    var onClose: () -> Void

    public init(model: StowPlanModel, onClose: @escaping () -> Void) {
        self.model = model
        self.onClose = onClose
    }

    public var body: some View {
        VStack(spacing: 0) {
            header
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: 20) {
                    content
                }
                .padding(20)
            }
            Divider()
            footer
        }
        .frame(minWidth: 760, idealWidth: 820, minHeight: 640, idealHeight: 760)
    }

    // MARK: Header

    private var headerSymbol: String {
        guard let fit = model.stowPlan?.fit else { return "externaldrive" }
        return switch fit {
        case .green: "externaldrive.badge.checkmark"
        case .amber: "externaldrive.badge.exclamationmark"
        default: "externaldrive.badge.xmark"
        }
    }

    private var header: some View {
        HStack(alignment: .center, spacing: 12) {
            Image(systemName: headerSymbol)
                .font(.largeTitle)
                .foregroundStyle(model.stowPlan?.fit.color ?? .secondary)
            VStack(alignment: .leading, spacing: 2) {
                Text("Stow plan").font(.title2.bold())
                Text(subtitle).foregroundStyle(.secondary)
            }
            Spacer()
            if let stowPlan = model.stowPlan {
                FitBadge(label: stowPlan.fit.label, color: stowPlan.fit.color)
            }
        }
        .padding(20)
    }

    private var subtitle: String {
        guard let stowPlan = model.stowPlan else { return "Working out how much space this needs…" }
        if stowPlan.loadoutId != nil, let first = stowPlan.changes.first, stowPlan.changes.count > 1 {
            return "\(stowPlan.changes.count) items, starting with \(first.title). Nothing downloads until you start."
        }
        return stowPlan.changes.count == 1
            ? "\(stowPlan.changes[0].title). Nothing downloads until you start."
            : "\(stowPlan.changes.count) changes. Nothing downloads until you start."
    }

    // MARK: Content

    @ViewBuilder
    private var content: some View {
        if case .failed(let message) = model.phase, model.stowPlan == nil {
            ContentUnavailableView("Couldn't make a stow plan", systemImage: "exclamationmark.triangle", description: Text(message))
        } else if let stowPlan = model.stowPlan {
            if let reason = model.staleReason {
                staleBanner(reason)
            }
            if stowPlan.status == .resolving {
                ProgressView("Checking sizes with each publisher…").frame(maxWidth: .infinity)
            }
            totals(stowPlan)
            issues(stowPlan)
            if !stowPlan.suggestions.isEmpty { suggestions(stowPlan) }
            drives(stowPlan)
            categories(stowPlan)
            items(stowPlan)
            if !stowPlan.models.isEmpty { models(stowPlan) }
        } else {
            ProgressView("Working out the stow plan…").frame(maxWidth: .infinity, minHeight: 200)
        }
    }

    private func staleBanner(_ reason: String) -> some View {
        HStack {
            Image(systemName: "arrow.triangle.2.circlepath").foregroundStyle(.orange)
            Text(reason)
            Spacer()
            Button("Refresh stow plan") { Task { await model.recreate() } }
        }
        .padding(10)
        .background(.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 8))
    }

    private func totals(_ stowPlan: Schemas.StowPlan) -> some View {
        GroupBox {
            Grid(alignment: .leading, horizontalSpacing: 24, verticalSpacing: 12) {
                GridRow {
                    Figure(
                        title: "Download",
                        value: Format.bytes(stowPlan.totals.downloadBytes),
                        detail: stowPlan.totals.hasEstimates ? "Some sizes are estimates" : "Exact sizes"
                    )
                    Figure(
                        title: "Space on disk after",
                        value: Format.bytes(stowPlan.totals.storedAfterBytes),
                        detail: Format.signedBytes(stowPlan.totals.storedDeltaBytes) + " from now"
                    )
                    Figure(
                        title: "Time to download",
                        value: model.etaText.map { "About \($0)" } ?? "Unknown",
                        detail: bandwidthDetail(stowPlan.totals)
                    )
                }
            }
            .padding(4)
        }
    }

    private func bandwidthDetail(_ totals: Schemas.StowPlan.TotalsPayload) -> String {
        guard let bps = totals.bandwidthBps else { return "No speed measured yet" }
        let source = switch totals.bandwidthSource {
        case .measured: "recent downloads"
        case .probe: "a speed test"
        case .unknown: "a guess"
        }
        return "At \(Format.rate(bps)), from \(source)"
    }

    @ViewBuilder
    private func issues(_ stowPlan: Schemas.StowPlan) -> some View {
        if !stowPlan.blockers.isEmpty || !stowPlan.warnings.isEmpty {
            VStack(alignment: .leading, spacing: 6) {
                ForEach(stowPlan.blockers) { issue in
                    Label {
                        Text(issue.message)
                    } icon: {
                        Image(systemName: "xmark.octagon.fill").foregroundStyle(.red)
                    }
                }
                ForEach(stowPlan.warnings) { issue in
                    Label {
                        Text(issue.message)
                    } icon: {
                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(10)
            .background((stowPlan.blockers.isEmpty ? Color.orange : Color.red).opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
        }
    }

    private func suggestions(_ stowPlan: Schemas.StowPlan) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Make it fit").font(.headline)
            ForEach(stowPlan.suggestions) { suggestion in
                HStack {
                    Image(systemName: Format.suggestionSymbol(suggestion.kind)).frame(width: 20)
                    VStack(alignment: .leading) {
                        Text(suggestion.title)
                        Text("Saves \(Format.bytes(suggestion.savesBytes)) on \(model.volumeName(suggestion.dockId))"
                             + (suggestion.resolves == true ? ", enough to fit" : ""))
                            .font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button("Use this") { Task { await model.accept(suggestion) } }
                        .disabled(model.phase != .ready)
                }
                .padding(8)
                .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 6))
            }
        }
    }

    private func drives(_ stowPlan: Schemas.StowPlan) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Drives").font(.headline)
            ForEach(stowPlan.docks) { dock in
                DriveStowPlanView(dock: dock)
            }
        }
    }

    private func categories(_ stowPlan: Schemas.StowPlan) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("By category").font(.headline)
            let total = max(stowPlan.categories.reduce(0) { $0 + $1.bytes }, 1)
            SegmentBar(
                segments: stowPlan.categories.map { .init(label: Format.category($0.category), bytes: $0.bytes, color: categoryColor($0.category)) },
                total: total
            )
            Grid(alignment: .leading, horizontalSpacing: 16, verticalSpacing: 4) {
                ForEach(stowPlan.categories.sorted { $0.bytes > $1.bytes }) { category in
                    GridRow {
                        HStack(spacing: 6) {
                            RoundedRectangle(cornerRadius: 2).fill(categoryColor(category.category)).frame(width: 10, height: 10)
                            Text(Format.category(category.category))
                        }
                        Text(category.count == 1 ? "1 item" : "\(category.count) items").foregroundStyle(.secondary)
                        Text(Format.bytes(category.bytes)).monospacedDigit().gridColumnAlignment(.trailing)
                    }
                }
            }
        }
    }

    private func items(_ stowPlan: Schemas.StowPlan) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Items").font(.headline)
            Grid(alignment: .leading, horizontalSpacing: 14, verticalSpacing: 6) {
                GridRow {
                    Text("Item")
                    Text("Drive")
                    Text("Download").gridColumnAlignment(.trailing)
                    Text("On disk").gridColumnAlignment(.trailing)
                    Text("Peak extra").gridColumnAlignment(.trailing)
                }
                .font(.caption).foregroundStyle(.secondary)
                Divider().gridCellUnsizedAxes(.horizontal)
                ForEach(stowPlan.changes) { change in
                    GridRow {
                        VStack(alignment: .leading, spacing: 1) {
                            HStack(spacing: 4) {
                                Text(change.title)
                                if change.licenceReview {
                                    Image(systemName: "doc.badge.ellipsis").foregroundStyle(.orange).help("Licence under review")
                                }
                            }
                            Text(changeDetail(change)).font(.caption).foregroundStyle(.secondary)
                        }
                        Text(model.volumeName(change.dockId)).foregroundStyle(.secondary)
                        sizeText(change.resolution.downloadBytes, change)
                        sizeText(change.resolution.storedBytes, change)
                        sizeText(change.resolution.transientBytes, change)
                    }
                }
            }
        }
    }

    private func changeDetail(_ change: Schemas.PlannedChange) -> String {
        let op: String = switch change.change {
        case .add: "Add"
        case .change: "Change"
        case .move: "Move"
        case .remove: "Remove"
        }
        var parts = [op, Format.category(change.category), change.variant]
        if change.addedBy == .requires { parts.append("needed by another item") }
        if change.addedBy == .suggestion { parts.append("suggested") }
        return parts.joined(separator: " · ")
    }

    @ViewBuilder
    private func sizeText(_ bytes: Int64?, _ change: Schemas.PlannedChange) -> some View {
        switch change.resolution.state {
        case .pending:
            ProgressView().controlSize(.mini)
        case .failed:
            Image(systemName: "exclamationmark.triangle").foregroundStyle(.orange)
                .help(change.resolution.error?.value1.detail ?? "Couldn't check the size")
        case .resolved, .notNeeded:
            Text(bytes.map { (change.resolution.accuracy == .estimate ? "~" : "") + Format.bytes($0) } ?? "—")
                .monospacedDigit()
                .help(change.resolution.error?.value1.detail ?? "")
        }
    }

    private func models(_ stowPlan: Schemas.StowPlan) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("AI models").font(.headline)
            ForEach(stowPlan.models) { fit in
                HStack {
                    Text("\(fit.supplyId) \(fit.variant)")
                    Spacer()
                    Text("Needs \(Format.bytes(fit.ramBytes)) of \(Format.bytes(fit.gpuBudgetBytes)) memory")
                        .foregroundStyle(.secondary)
                    FitBadge(
                        label: fit.fit == .fits ? "Fits" : fit.fit == .tight ? "Tight" : "Too large",
                        color: fit.fit == .fits ? .green : fit.fit == .tight ? .orange : .red
                    )
                }
            }
        }
    }

    // MARK: Footer and gate

    private var footer: some View {
        VStack(alignment: .leading, spacing: 10) {
            if model.needsOverride && model.hardBlockers.isEmpty {
                Toggle(isOn: $model.overrideChosen) {
                    Text("Stow anyway, even though it may not fit").foregroundStyle(.red)
                }
                .toggleStyle(.checkbox)
            }
            if model.showsAcknowledgement, let ack = model.stowPlan?.acknowledgement {
                VStack(alignment: .leading, spacing: 4) {
                    Text("To continue, type: **\(ack.text)**").font(.callout)
                    TextField(ack.text, text: $model.acknowledgementInput)
                        .textFieldStyle(.roundedBorder)
                }
            }
            if let error = model.actionError {
                Label(error, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.orange)
            }
            HStack {
                if model.phase == .applied {
                    Label("Stowing started: \(model.appliedJobs.count) jobs queued.", systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green)
                } else if let reason = model.applyBlockedReason {
                    Text(reason).font(.callout).foregroundStyle(.secondary)
                }
                Spacer()
                Button(model.phase == .applied ? "Done" : "Cancel", action: onClose)
                    .keyboardShortcut(.cancelAction)
                if model.phase != .applied {
                    Button(model.overrideChosen ? "Stow anyway" : "Start stowing") {
                        Task { await model.apply() }
                    }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!model.canApply)
                    .tint(model.overrideChosen ? .red : .accentColor)
                }
            }
        }
        .padding(20)
    }
}

/// One drive's space after the stow plan, with the peak during a resupply and the reserve that must stay free.
struct DriveStowPlanView: View {
    var dock: Schemas.DockPlan

    var body: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    Image(systemName: "externaldrive.fill")
                    Text(dock.name).font(.headline)
                    Text("\(Format.bytes(dock.capacityBytes)) drive").foregroundStyle(.secondary)
                    Spacer()
                    FitBadge(label: dock.fit.label, color: dock.fit.color)
                }
                SegmentBar(segments: segments, total: dock.capacityBytes, height: 18)
                HStack(spacing: 12) {
                    LegendItem(label: "Other files", color: .gray)
                    LegendItem(label: "Resupply after", color: .blue)
                    LegendItem(label: "Overhead", color: .teal)
                    LegendItem(label: "Peak during resupply", color: .purple, striped: true)
                    LegendItem(label: "Reserve", color: .orange, striped: true)
                }
                Grid(alignment: .leading, horizontalSpacing: 20, verticalSpacing: 8) {
                    GridRow {
                        Figure(title: "Free now", value: Format.bytes(dock.freeBytes))
                        Figure(title: "Resupply now", value: Format.bytes(dock.steadyBeforeBytes))
                        Figure(title: "Resupply after", value: Format.bytes(dock.steadyBytes))
                        Figure(title: "Overhead", value: Format.bytes(dock.overheadBytes))
                    }
                    GridRow {
                        Figure(title: "Peak during replacement", value: Format.bytes(dock.peakBytes),
                               detail: "+\(Format.bytes(dock.peakExtraBytes)) while a resupply runs")
                        Figure(title: "Reserve kept free", value: Format.bytes(dock.reserveBytes))
                        Figure(title: "Available to Snug Harbor", value: Format.bytes(dock.availableBytes))
                        Figure(title: "Headroom", value: Format.signedBytes(dock.headroomBytes),
                               emphasis: dock.headroomBytes < 0 ? .red : nil)
                    }
                }
            }
            .padding(4)
        }
    }

    private var segments: [SegmentBar.Segment] {
        let other = max(0, dock.capacityBytes - dock.freeBytes - dock.storesUsedBytes)
        return [
            .init(label: "Other files", bytes: other, color: .gray),
            .init(label: "Resupply after", bytes: dock.steadyBytes, color: .blue),
            .init(label: "Overhead", bytes: dock.overheadBytes, color: .teal),
            .init(label: "Peak during resupply", bytes: dock.peakExtraBytes, color: .purple, striped: true),
            .init(label: "Reserve", bytes: dock.reserveBytes, color: .orange, striped: true),
        ]
    }
}
