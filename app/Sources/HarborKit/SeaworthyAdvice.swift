import Foundation
import HarborAPI
import Observation

/// Where in the Mac app the user can act on a seaworthy check.
public enum SeaworthyDestination: Equatable, Sendable {
    /// The Services list on the Status screen.
    case services
    case stores
    case storage
    case sharing
    case mediaSettings
    case photosSettings

    /// What the user calls it, such as "Media settings".
    public var label: String {
        switch self {
        case .services: "Services"
        case .stores: "Stores"
        case .storage: "Storage"
        case .sharing: "Sharing"
        case .mediaSettings: "Media settings"
        case .photosSettings: "Photos settings"
        }
    }

    public var buttonTitle: String { "Open \(label)" }

    public init(_ screen: Schemas.SeaworthyCheck.FixScreenPayload) {
        switch screen {
        case .services: self = .services
        case .stores: self = .stores
        case .storage: self = .storage
        case .sharing: self = .sharing
        case .media: self = .mediaSettings
        case .photos: self = .photosSettings
        }
    }
}

/// What the app shows and offers for a seaworthy check beyond its status: the decisions behind the check row.
public enum SeaworthyAdvice {
    /// Whether a check needs the user's attention.
    public static func isProblem(_ check: Schemas.SeaworthyCheck) -> Bool {
        check.result == .fail || check.result == .warn
    }

    /// The steps to show, and whether they're a numbered list. Without `steps` (an older harbord) the one-line `fix`
    /// stands in, unnumbered.
    public static func todo(_ check: Schemas.SeaworthyCheck) -> (items: [String], numbered: Bool) {
        guard isProblem(check) else { return ([], false) }
        let steps = (check.steps ?? []).filter { !$0.isEmpty }
        if !steps.isEmpty { return (steps, true) }
        if let fix = check.fix, !fix.isEmpty { return ([fix], false) }
        return ([], false)
    }

    /// The what-it-affects sentence, when harbord sent one.
    public static func impact(_ check: Schemas.SeaworthyCheck) -> String? {
        guard isProblem(check), let impact = check.impact, !impact.isEmpty else { return nil }
        return impact
    }

    /// Whether `message` is technical detail to tuck away: only when the check has plain-words guidance to put first.
    public static func demotesMessage(_ check: Schemas.SeaworthyCheck) -> Bool {
        impact(check) != nil || todo(check).numbered
    }

    /// The setting the privileged helper can apply, when there is one.
    public static func fixAction(_ check: Schemas.SeaworthyCheck) -> Schemas.SeaworthyCheck.FixActionPayload? {
        isProblem(check) ? check.fixAction : nil
    }

    /// Where to send the user: the check's `fix_screen`, or the screen of what it's about when it names none.
    public static func destination(_ check: Schemas.SeaworthyCheck) -> SeaworthyDestination? {
        guard isProblem(check) else { return nil }
        if let screen = check.fixScreen { return SeaworthyDestination(screen) }
        if check.subject?.serviceId != nil { return .services }
        if check.subject?.storeId != nil { return .stores }
        if check.subject?.dockId != nil { return .storage }
        return nil
    }

    /// Failures first, then warnings, each in the order the run made them.
    public static func problems(in run: Schemas.SeaworthyRun) -> [Schemas.SeaworthyCheck] {
        run.checks.filter { $0.result == .fail } + run.checks.filter { $0.result == .warn }
    }

    /// The headline over a run's problems, such as "2 failed, 1 warning"; nil when nothing needs attention.
    public static func attentionSummary(_ run: Schemas.SeaworthyRun) -> String? {
        let failed = run.checks.filter { $0.result == .fail }.count
        let warned = run.checks.filter { $0.result == .warn }.count
        var parts: [String] = []
        if failed > 0 { parts.append("\(failed) failed") }
        if warned > 0 { parts.append("\(warned) \(warned == 1 ? "warning" : "warnings")") }
        return parts.isEmpty ? nil : parts.joined(separator: ", ")
    }

    /// The run to start after fixing something in `run`. A drill can't be repeated unattended, so it has none.
    public static func rerunLevel(_ run: Schemas.SeaworthyRun) -> Schemas.SeaworthyLevel? {
        run.level == .offlineDrill ? nil : run.level
    }
}

/// Applies the fixes the check rows offer, remembering which is running and which failed, so the row can show it.
@MainActor
@Observable
public final class SeaworthyFixModel {
    public let store: HarborStore
    let daemon: DaemonController
    let appVersion: String

    /// The id of the check being fixed.
    public private(set) var fixing: String?
    /// The reason a fix failed, by check id.
    public private(set) var errors: [String: String] = [:]
    /// The ids of checks whose fix was applied; the next run confirms it.
    public private(set) var applied: Set<String> = []

    public init(store: HarborStore, daemon: DaemonController, appVersion: String) {
        self.store = store
        self.daemon = daemon
        self.appVersion = appVersion
    }

    /// Applies the check's fix the way onboarding does, then starts the run over so the result shows.
    public func fix(_ check: Schemas.SeaworthyCheck, in run: Schemas.SeaworthyRun) async {
        guard let action = SeaworthyAdvice.fixAction(check), fixing == nil else { return }
        errors[check.id] = nil
        fixing = check.id
        defer { fixing = nil }
        switch action {
        case .backgroundItem:
            if daemon.status == .requiresApproval {
                daemon.openLoginItemsSettings()
                return
            }
            await daemon.install(appVersion: appVersion)
            if let message = daemon.error {
                errors[check.id] = message
                return
            }
            // Waiting for the user to approve the background item in System Settings; nothing is fixed yet.
            guard daemon.status == .enabled else { return }
        case .confirmFixedAddress:
            guard await store.updateLanSettings(.init(fixedAddressConfirmed: true)) else {
                errors[check.id] = store.lastError ?? "Couldn't confirm the address."
                store.dismissError()
                return
            }
        default:
            do {
                try await store.helper.apply(action)
            } catch {
                errors[check.id] = HarborStore.describe(error)
                return
            }
        }
        applied.insert(check.id)
        if let level = SeaworthyAdvice.rerunLevel(run) { await store.runSeaworthy(level) }
    }
}
