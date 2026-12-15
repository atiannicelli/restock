import HarborAPI
import HarborKit
import SwiftUI

/// The storage plan, shown before anything is stocked: what it downloads, how much space it takes on each drive at
/// its peak, and whether it fits. A plan that doesn't fit is blocked until the user takes a suggestion or overrides.
public struct PlanSheet: View {
    @Bindable var model: PlanModel
    var onClose: () -> Void

    public init(model: PlanModel, onClose: @escaping () -> Void) {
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
        guard let fit = model.plan?.fit else { return "externaldrive" }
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
                .foregroundStyle(model.plan?.fit.color ?? .secondary)
            VStack(alignment: .leading, spacing: 2) {
                Text("Storage plan").font(.title2.bold())
                Text(subtitle).foregroundStyle(.secondary)
            }
            Spacer()
            if let plan = model.plan {
                FitBadge(label: plan.fit.label, color: plan.fit.color)
            }
        }
        .padding(20)
    }

    private var subtitle: String {
        guard let plan = model.plan else { return "Working out how much space this needs…" }
        if plan.kitId != nil, let first = plan.changes.first, plan.changes.count > 1 {
            return "\(plan.changes.count) items, starting with \(first.title). Nothing downloads until you start."
        }
        return plan.changes.count == 1
            ? "\(plan.changes[0].title). Nothing downloads until you start."
            : "\(plan.changes.count) changes. Nothing downloads until you start."
    }

    // MARK: Content

    @ViewBuilder
    private var content: some View {
        if case .failed(let message) = model.phase, model.plan == nil {
            ContentUnavailableView("Couldn't make a plan", systemImage: "exclamationmark.triangle", description: Text(message))
        } else if let plan = model.plan {
            if let reason = model.staleReason {
                staleBanner(reason)
            }
            if plan.status == .resolving {
                ProgressView("Checking sizes with each publisher…").frame(maxWidth: .infinity)
            }
            totals(plan)
            issues(plan)
            if !plan.suggestions.isEmpty { suggestions(plan) }
            drives(plan)
            categories(plan)
            items(plan)
            if !plan.models.isEmpty { models(plan) }
        } else {
            ProgressView("Working out the plan…").frame(maxWidth: .infinity, minHeight: 200)
        }
    }

    private func staleBanner(_ reason: String) -> some View {
        HStack {
            Image(systemName: "arrow.triangle.2.circlepath").foregroundStyle(.orange)
            Text(reason)
            Spacer()
            Button("Refresh plan") { Task { await model.recreate() } }
        }
        .padding(10)
        .background(.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 8))
    }

    private func totals(_ plan: Schemas.Plan) -> some View {
        GroupBox {
            Grid(alignment: .leading, horizontalSpacing: 24, verticalSpacing: 12) {
                GridRow {
                    Figure(
                        title: "Download",
                        value: Format.bytes(plan.totals.downloadBytes),
                        detail: plan.totals.hasEstimates ? "Some sizes are estimates" : "Exact sizes"
                    )
                    Figure(
                        title: "Space on disk after",
                        value: Format.bytes(plan.totals.storedAfterBytes),
                        detail: Format.signedBytes(plan.totals.storedDeltaBytes) + " from now"
                    )
                    Figure(
                        title: "Time to download",
                        value: model.etaText.map { "About \($0)" } ?? "Unknown",
                        detail: bandwidthDetail(plan.totals)
                    )
                }
            }
            .padding(4)
        }
    }

    private func bandwidthDetail(_ totals: Schemas.Plan.TotalsPayload) -> String {
        guard let bps = totals.bandwidthBps else { return "No speed measured yet" }
        let source = switch totals.bandwidthSource {
        case .measured: "recent downloads"
        case .probe: "a speed test"
        case .unknown: "a guess"
        }
        return "At \(Format.rate(bps)), from \(source)"
    }

    @ViewBuilder
    private func issues(_ plan: Schemas.Plan) -> some View {
        if !plan.blockers.isEmpty || !plan.warnings.isEmpty {
            VStack(alignment: .leading, spacing: 6) {
                ForEach(plan.blockers) { issue in
                    Label {
                        Text(issue.message)
                    } icon: {
                        Image(systemName: "xmark.octagon.fill").foregroundStyle(.red)
                    }
                }
                ForEach(plan.warnings) { issue in
                    Label {
                        Text(issue.message)
                    } icon: {
                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(10)
            .background((plan.blockers.isEmpty ? Color.orange : Color.red).opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
        }
    }

    private func suggestions(_ plan: Schemas.Plan) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Make it fit").font(.headline)
            ForEach(plan.suggestions) { suggestion in
                HStack {
                    Image(systemName: Format.suggestionSymbol(suggestion.kind)).frame(width: 20)
                    VStack(alignment: .leading) {
                        Text(suggestion.title)
                        Text("Saves \(Format.bytes(suggestion.savesBytes)) on \(model.volumeName(suggestion.volumeId))"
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

    private func drives(_ plan: Schemas.Plan) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Drives").font(.headline)
            ForEach(plan.volumes) { volume in
                DrivePlanView(volume: volume)
            }
        }
    }

    private func categories(_ plan: Schemas.Plan) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("By category").font(.headline)
            let total = max(plan.categories.reduce(0) { $0 + $1.bytes }, 1)
            SegmentBar(
                segments: plan.categories.map { .init(label: Format.category($0.category), bytes: $0.bytes, color: categoryColor($0.category)) },
                total: total
            )
            Grid(alignment: .leading, horizontalSpacing: 16, verticalSpacing: 4) {
                ForEach(plan.categories.sorted { $0.bytes > $1.bytes }) { category in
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

    private func items(_ plan: Schemas.Plan) -> some View {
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
                ForEach(plan.changes) { change in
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
                        Text(model.volumeName(change.volumeId)).foregroundStyle(.secondary)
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

    private func models(_ plan: Schemas.Plan) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("AI models").font(.headline)
            ForEach(plan.models) { fit in
                HStack {
                    Text("\(fit.itemId) \(fit.variant)")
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
                    Text("Stock anyway, even though it may not fit").foregroundStyle(.red)
                }
                .toggleStyle(.checkbox)
            }
            if model.showsAcknowledgement, let ack = model.plan?.acknowledgement {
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
                    Label("Stocking started: \(model.appliedJobs.count) jobs queued.", systemImage: "checkmark.circle.fill")
                        .foregroundStyle(.green)
                } else if let reason = model.applyBlockedReason {
                    Text(reason).font(.callout).foregroundStyle(.secondary)
                }
                Spacer()
                Button(model.phase == .applied ? "Done" : "Cancel", action: onClose)
                    .keyboardShortcut(.cancelAction)
                if model.phase != .applied {
                    Button(model.overrideChosen ? "Stock anyway" : "Start stocking") {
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

/// One drive's space after the plan, with the peak during a restock and the reserve that must stay free.
struct DrivePlanView: View {
    var volume: Schemas.VolumePlan

    var body: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 10) {
                HStack {
                    Image(systemName: "externaldrive.fill")
                    Text(volume.name).font(.headline)
                    Text("\(Format.bytes(volume.capacityBytes)) drive").foregroundStyle(.secondary)
                    Spacer()
                    FitBadge(label: volume.fit.label, color: volume.fit.color)
                }
                SegmentBar(segments: segments, total: volume.capacityBytes, height: 18)
                HStack(spacing: 12) {
                    LegendItem(label: "Other files", color: .gray)
                    LegendItem(label: "Restock after", color: .blue)
                    LegendItem(label: "Overhead", color: .teal)
                    LegendItem(label: "Peak during restock", color: .purple, striped: true)
                    LegendItem(label: "Reserve", color: .orange, striped: true)
                }
                Grid(alignment: .leading, horizontalSpacing: 20, verticalSpacing: 8) {
                    GridRow {
                        Figure(title: "Free now", value: Format.bytes(volume.freeBytes))
                        Figure(title: "Restock now", value: Format.bytes(volume.steadyBeforeBytes))
                        Figure(title: "Restock after", value: Format.bytes(volume.steadyBytes))
                        Figure(title: "Overhead", value: Format.bytes(volume.overheadBytes))
                    }
                    GridRow {
                        Figure(title: "Peak during replacement", value: Format.bytes(volume.peakBytes),
                               detail: "+\(Format.bytes(volume.peakExtraBytes)) while a restock runs")
                        Figure(title: "Reserve kept free", value: Format.bytes(volume.reserveBytes))
                        Figure(title: "Available to Snug Harbor", value: Format.bytes(volume.availableBytes))
                        Figure(title: "Headroom", value: Format.signedBytes(volume.headroomBytes),
                               emphasis: volume.headroomBytes < 0 ? .red : nil)
                    }
                }
            }
            .padding(4)
        }
    }

    private var segments: [SegmentBar.Segment] {
        let other = max(0, volume.capacityBytes - volume.freeBytes - volume.restockUsedBytes)
        return [
            .init(label: "Other files", bytes: other, color: .gray),
            .init(label: "Restock after", bytes: volume.steadyBytes, color: .blue),
            .init(label: "Overhead", bytes: volume.overheadBytes, color: .teal),
            .init(label: "Peak during restock", bytes: volume.peakExtraBytes, color: .purple, striped: true),
            .init(label: "Reserve", bytes: volume.reserveBytes, color: .orange, striped: true),
        ]
    }
}
