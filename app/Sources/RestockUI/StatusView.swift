import RestockAPI
import RestockKit
import SwiftUI

/// Jobs and progress, services, alerts and the internet connection.
struct StatusView: View {
    var env: AppEnvironment
    private var store: RestockStore { env.store }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                header
                if !store.alerts.isEmpty { alerts }
                jobs
                services
                if !store.recentJobs.isEmpty { recent }
            }
            .padding(20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var header: some View {
        HStack(spacing: 16) {
            Image(systemName: store.healthSymbol).font(.system(size: 34)).foregroundStyle(.tint)
            VStack(alignment: .leading, spacing: 2) {
                Text(store.healthSummary).font(.title2.bold())
                if let connectivity = store.connectivity {
                    HStack(spacing: 6) {
                        StatusDot(color: connectivity.state == .online ? .green : connectivity.state == .degraded ? .orange : .red)
                        Text("\(Format.connectivity(connectivity.state)) since \(Format.relative(connectivity.since))")
                        if let autoShareAt = connectivity.autoShareAt, !(store.lan?.sharing ?? false) {
                            Text("· sharing turns on \(Format.relative(autoShareAt))")
                        }
                    }
                    .foregroundStyle(.secondary)
                }
            }
            Spacer()
            if let run = store.latestReadiness {
                VStack(alignment: .trailing, spacing: 2) {
                    Text("Offline readiness").font(.caption).foregroundStyle(.secondary)
                    Label(readinessText(run), systemImage: run.state == .passed ? "checkmark.shield.fill" : "exclamationmark.shield.fill")
                        .foregroundStyle(run.state == .passed ? .green : run.state == .failed ? .red : .orange)
                }
            }
        }
    }

    private func readinessText(_ run: Schemas.ReadinessRun) -> String {
        let summary = run.summary
        return "\(summary.pass) passed, \(summary.warn) warnings, \(summary.fail) failed"
    }

    private var alerts: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Alerts").font(.headline)
            ForEach(store.alerts) { alert in
                HStack(alignment: .top) {
                    Image(systemName: alert.severity.symbol).foregroundStyle(alert.severity.color)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(alert.title).bold()
                        Text(alert.message).foregroundStyle(.secondary)
                        Text(Format.relative(alert.lastSeenAt) + (alert.count > 1 ? " · \(alert.count) times" : ""))
                            .font(.caption).foregroundStyle(.tertiary)
                    }
                    Spacer()
                    Button("Dismiss") { Task { await store.acknowledge(alert) } }
                }
                .padding(10)
                .background(alert.severity.color.opacity(0.08), in: RoundedRectangle(cornerRadius: 8))
            }
        }
    }

    private var jobs: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack {
                Text("Restocking").font(.headline)
                Spacer()
                if let queue = store.queue {
                    Toggle("Pause all", isOn: Binding(
                        get: { queue.paused },
                        set: { paused in Task { await store.pauseQueue(paused) } }
                    ))
                    .toggleStyle(.switch)
                    .controlSize(.small)
                }
            }
            if store.runningJobs.isEmpty && store.queuedJobs.isEmpty {
                Text("Nothing is downloading right now.").foregroundStyle(.secondary)
            }
            ForEach(store.runningJobs) { job in
                JobRow(job: job) { Task { await store.cancelJob(job) } }
            }
            if !store.queuedJobs.isEmpty {
                Text("Waiting").font(.subheadline).foregroundStyle(.secondary).padding(.top, 4)
                ForEach(store.queuedJobs) { job in
                    JobRow(job: job) { Task { await store.cancelJob(job) } }
                }
            }
        }
    }

    private var services: some View {
        VStack(alignment: .leading, spacing: 8) {
            Text("Services").font(.headline)
            Grid(alignment: .leading, horizontalSpacing: 14, verticalSpacing: 8) {
                ForEach(store.services) { service in
                    GridRow {
                        HStack(spacing: 6) {
                            StatusDot(color: service.state.color)
                            Text(service.title)
                        }
                        Text(Format.service(service.state)).foregroundStyle(.secondary)
                        Text(service.stateReason ?? service.port.map { "Port \($0)" } ?? "")
                            .foregroundStyle(.secondary).lineLimit(1)
                        HStack {
                            if service.state == .running || service.state == .unhealthy {
                                Button("Restart") { Task { await store.service(service, .restart) } }
                                Button("Stop") { Task { await store.service(service, .stop) } }
                            } else if service.state != .unavailable {
                                Button("Start") { Task { await store.service(service, .start) } }
                            }
                        }
                        .controlSize(.small)
                    }
                }
            }
        }
    }

    private var recent: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("Recently finished").font(.headline)
            ForEach(store.recentJobs.prefix(8)) { job in
                HStack {
                    Image(systemName: job.state == .succeeded ? "checkmark.circle" : job.state == .failed ? "xmark.circle" : "minus.circle")
                        .foregroundStyle(job.state == .succeeded ? .green : job.state == .failed ? .red : .secondary)
                    Text(job.title)
                    Text(Format.jobKind(job.kind)).foregroundStyle(.secondary)
                    Spacer()
                    Text(job.resultMessage ?? job.error?.value1.title ?? "").foregroundStyle(.secondary).lineLimit(1)
                    if let finished = job.finishedAt {
                        Text(Format.relative(finished)).foregroundStyle(.tertiary)
                    }
                }
            }
        }
    }
}

struct JobRow: View {
    var job: Schemas.Job
    var onCancel: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Text(job.title).bold()
                Text(Format.jobKind(job.kind)).foregroundStyle(.secondary)
                if let phase = job.phase?.value1 {
                    Text("· \(Format.phase(phase))").foregroundStyle(.secondary)
                }
                Spacer()
                Text(detail).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                Button("Cancel", systemImage: "xmark.circle.fill", action: onCancel)
                    .labelStyle(.iconOnly).buttonStyle(.borderless)
            }
            if job.state == .running {
                ProgressView(value: job.progress.fraction ?? 0)
                    .progressViewStyle(.linear)
            }
        }
        .padding(10)
        .background(.quaternary.opacity(0.4), in: RoundedRectangle(cornerRadius: 8))
    }

    private var detail: String {
        if job.state == .queued {
            return job.waitingReason.map { "Waiting: \($0.rawValue.replacingOccurrences(of: "_", with: " "))" } ?? "Queued"
        }
        var parts: [String] = []
        if let total = job.progress.bytesTotal {
            parts.append("\(Format.bytes(job.progress.bytesDone)) of \(Format.bytes(total))")
        }
        if let rate = job.progress.rateBps { parts.append(Format.rate(rate)) }
        if let eta = job.progress.etaSeconds { parts.append("\(Format.duration(seconds: eta)) left") }
        if parts.isEmpty, let message = job.progress.message { parts.append(message) }
        return parts.joined(separator: " · ")
    }
}
