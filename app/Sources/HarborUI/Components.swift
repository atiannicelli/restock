import AppKit
import HarborAPI
import HarborKit
import SwiftUI

extension Schemas.StowPlan.FitPayload {
    var color: Color {
        switch self {
        case .green: .green
        case .amber: .orange
        case .red: .red
        case .unknown: .secondary
        }
    }

    var label: String {
        switch self {
        case .green: "Fits"
        case .amber: "Tight"
        case .red: "Doesn't fit"
        case .unknown: "Working out…"
        }
    }
}

extension Schemas.FitStatus {
    var color: Color {
        switch self {
        case .green: .green
        case .amber: .orange
        case .red: .red
        }
    }

    var label: String {
        switch self {
        case .green: "Fits"
        case .amber: "Tight"
        case .red: "Doesn't fit"
        }
    }
}

struct FitBadge: View {
    var label: String
    var color: Color

    var body: some View {
        Text(label)
            .font(.caption.weight(.semibold))
            .padding(.horizontal, 8)
            .padding(.vertical, 3)
            .foregroundStyle(color)
            .background(color.opacity(0.15), in: Capsule())
    }
}

struct StatusDot: View {
    var color: Color

    var body: some View {
        Circle().fill(color).frame(width: 8, height: 8)
    }
}

/// A labelled figure in a grid: "Download · 41.2 GB".
struct Figure: View {
    var title: String
    var value: String
    var detail: String?
    var emphasis: Color?

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value).font(.title3.monospacedDigit().weight(.medium)).foregroundStyle(emphasis ?? .primary)
            if let detail { Text(detail).font(.caption2).foregroundStyle(.secondary) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// A horizontal bar split into labelled segments, scaled to `total`.
struct SegmentBar: View {
    struct Segment: Identifiable {
        var id: String { label }
        var label: String
        var bytes: Int64
        var color: Color
        var striped = false
    }

    var segments: [Segment]
    var total: Int64
    var height: CGFloat = 14

    var body: some View {
        GeometryReader { proxy in
            HStack(spacing: 1) {
                ForEach(segments.filter { $0.bytes > 0 }) { segment in
                    let width = max(2, proxy.size.width * CGFloat(Double(segment.bytes) / Double(max(total, 1))))
                    Rectangle()
                        .fill(segment.color.opacity(segment.striped ? 0.45 : 1))
                        .overlay {
                            if segment.striped {
                                Stripes().stroke(segment.color, lineWidth: 1).clipped()
                            }
                        }
                        .frame(width: width)
                        .help("\(segment.label): \(Format.bytes(segment.bytes))")
                }
                Spacer(minLength: 0)
            }
        }
        .frame(height: height)
        .background(Color.secondary.opacity(0.12))
        .clipShape(RoundedRectangle(cornerRadius: 4))
    }
}

private struct Stripes: Shape {
    func path(in rect: CGRect) -> Path {
        var path = Path()
        var x = rect.minX - rect.height
        while x < rect.maxX {
            path.move(to: CGPoint(x: x, y: rect.maxY))
            path.addLine(to: CGPoint(x: x + rect.height, y: rect.minY))
            x += 5
        }
        return path
    }
}

struct LegendItem: View {
    var label: String
    var color: Color
    var striped = false

    var body: some View {
        HStack(spacing: 4) {
            RoundedRectangle(cornerRadius: 2).fill(color.opacity(striped ? 0.45 : 1)).frame(width: 10, height: 10)
            Text(label).font(.caption).foregroundStyle(.secondary)
        }
    }
}

/// The dismissible banner for the last failed action.
struct ErrorBanner: View {
    @Bindable var store: HarborStore

    var body: some View {
        if let error = store.lastError {
            HStack(alignment: .firstTextBaseline) {
                Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
                VStack(alignment: .leading, spacing: 6) {
                    Text(error).textSelection(.enabled)
                    if store.lastErrorNeedsFullDiskAccess {
                        Button("Open Full Disk Access Settings") {
                            if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_AllFiles") {
                                NSWorkspace.shared.open(url)
                            }
                        }
                        .controlSize(.small)
                    }
                }
                Spacer()
                Button("Dismiss") { store.dismissError() }.buttonStyle(.borderless)
            }
            .padding(10)
            .background(.orange.opacity(0.12), in: RoundedRectangle(cornerRadius: 8))
        }
    }
}

/// What to do about harbord being installed but not answering.
struct DaemonStallNotice: View {
    let stall: DaemonStall

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.orange)
            VStack(alignment: .leading, spacing: 6) {
                Text(stall.message).fixedSize(horizontal: false, vertical: true)
                if let command = stall.command {
                    Text(command).font(.callout.monospaced()).textSelection(.enabled)
                }
            }
        }
    }
}

struct ConnectionBanner: View {
    var store: HarborStore
    var openSettings: () -> Void

    var body: some View {
        if case .unreachable(let reason) = store.connection {
            ContentUnavailableView {
                Label("Can't reach harbord", systemImage: "bolt.horizontal.circle")
            } description: {
                Text("The Snug Harbor background service isn't answering. Open Settings to check it's installed and allowed to run.\n\(reason)")
            } actions: {
                HStack {
                    Button("Try again") { Task { await store.refresh() } }
                    Button("Open Settings…", action: openSettings)
                }
                .fixedSize()
            }
        }
    }
}

extension Schemas.ServiceState {
    var color: Color {
        switch self {
        case .running: .green
        case .starting, .stopping: .yellow
        case .unhealthy: .orange
        case .failed: .red
        case .stopped, .unavailable: .secondary
        }
    }
}

extension Schemas.StoreEntry {
    var stateColor: Color {
        switch state {
        case .ready: freshness == .overdue ? .orange : .green
        case .stowing, .updating: .blue
        case .pending: .secondary
        case .failed: .red
        case .removing, .offline: .orange
        }
    }
}

extension Schemas.Alert.SeverityPayload {
    var color: Color {
        switch self {
        case .info: .blue
        case .warning: .orange
        case .critical: .red
        }
    }

    var symbol: String {
        switch self {
        case .info: "info.circle.fill"
        case .warning: "exclamationmark.triangle.fill"
        case .critical: "xmark.octagon.fill"
        }
    }
}

extension OnboardingModel.ChecklistItem.Result {
    var symbol: String {
        switch self {
        case .pass: "checkmark.circle.fill"
        case .warn: "exclamationmark.triangle.fill"
        case .fail: "xmark.circle.fill"
        case .unknown: "questionmark.circle"
        }
    }

    var color: Color {
        switch self {
        case .pass: .green
        case .warn: .orange
        case .fail: .red
        case .unknown: .secondary
        }
    }
}

extension Schemas.SeaworthyCheck.ResultPayload {
    var symbol: String {
        switch self {
        case .pass: "checkmark.circle.fill"
        case .warn: "exclamationmark.triangle.fill"
        case .fail: "xmark.circle.fill"
        case .skipped: "minus.circle"
        }
    }

    var color: Color {
        switch self {
        case .pass: .green
        case .warn: .orange
        case .fail: .red
        case .skipped: .secondary
        }
    }
}

/// Category colours for storage breakdowns, stable across screens.
func categoryColor(_ category: Schemas.CatalogCategory) -> Color {
    switch category {
    case .reference: .blue
    case .medical: .red
    case .survival: .orange
    case .foodAgriculture: .green
    case .repairDiy: .brown
    case .education: .purple
    case .books: .indigo
    case .computing: .teal
    case .communications: .cyan
    case .language: .mint
    case .maps: Color(red: 0.2, green: 0.6, blue: 0.35)
    case .ai: .pink
    case .media: .yellow
    case .apps: .gray
    case .runtime: Color(white: 0.55)
    }
}

struct QRCodeView: View {
    var text: String

    var body: some View {
        if let image = QRCode.image(for: text, scale: 6) {
            Image(decorative: image, scale: 1)
                .interpolation(.none)
                .resizable()
                .aspectRatio(1, contentMode: .fit)
                .padding(8)
                .background(.white, in: RoundedRectangle(cornerRadius: 8))
                .accessibilityLabel("QR code for \(text)")
        }
    }
}
