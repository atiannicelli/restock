import Foundation
import HarborAPI

/// Display text for sizes, rates, durations and contract enums. Sizes use decimal units, matching drive labels.
public enum Format {
    public static func bytes(_ value: Int64) -> String {
        value.formatted(.byteCount(style: .file, allowedUnits: .all, spellsOutZero: false))
    }

    public static func bytes(_ value: Int) -> String { bytes(Int64(value)) }

    /// A signed size, such as headroom or a stow plan's net change.
    public static func signedBytes(_ value: Int64) -> String {
        value < 0 ? "−" + bytes(-value) : "+" + bytes(value)
    }

    /// The contract's `*_bps` values are bytes per second.
    public static func rate(_ bytesPerSecond: Int) -> String {
        bytes(Int64(bytesPerSecond)) + "/s"
    }

    public static func duration(seconds: Int) -> String {
        if seconds < 60 { return "under a minute" }
        let units: Set<Duration.UnitsFormatStyle.Unit> = seconds >= 86_400 ? [.days, .hours] : [.hours, .minutes]
        return Duration.seconds(seconds).formatted(.units(allowed: units, width: .wide, maximumUnitCount: 2))
    }

    public static func percent(_ fraction: Double) -> String {
        fraction.formatted(.percent.precision(.fractionLength(0)))
    }

    public static func relative(_ date: Date, now: Date = Date()) -> String {
        date.formatted(.relative(presentation: .named, unitsStyle: .wide))
    }

    /// An ISO 8601 duration from the manifest, such as `P7D` or `PT6H`, as words.
    public static func isoDuration(_ text: String) -> String {
        guard let parts = ISODuration(text) else { return text }
        return parts.description
    }

    public static func schedule(_ schedule: Schemas.EffectiveSchedule) -> String {
        var text: String
        switch schedule.kind {
        case .manual:
            text = "Manual"
        case .onRelease:
            text = "On release"
            if let every = schedule.checkEvery { text += ", checked " + ISODuration.everyPhrase(every) }
        case .interval:
            text = schedule.every.map { "Every " + isoDuration($0).lowercasedFirst } ?? "On a schedule"
        }
        if let window = schedule.window { text += ", \(window.start)–\(window.end)" }
        if schedule.paused { text += " (paused)" }
        return text
    }

    public static func category(_ category: Schemas.CatalogCategory) -> String {
        switch category {
        case .reference: "Reference"
        case .medical: "Medical"
        case .survival: "Survival"
        case .foodAgriculture: "Food and farming"
        case .repairDiy: "Repair and DIY"
        case .education: "Education"
        case .books: "Books"
        case .computing: "Computing"
        case .communications: "Communications"
        case .language: "Language"
        case .maps: "Maps"
        case .ai: "AI models"
        case .media: "Media"
        case .apps: "Apps"
        case .runtime: "Runtime"
        }
    }

    public static func categorySymbol(_ category: Schemas.CatalogCategory) -> String {
        switch category {
        case .reference: "books.vertical"
        case .medical: "cross.case"
        case .survival: "flame"
        case .foodAgriculture: "leaf"
        case .repairDiy: "wrench.and.screwdriver"
        case .education: "graduationcap"
        case .books: "book"
        case .computing: "desktopcomputer"
        case .communications: "antenna.radiowaves.left.and.right"
        case .language: "character.bubble"
        case .maps: "map"
        case .ai: "sparkles"
        case .media: "play.rectangle"
        case .apps: "square.grid.2x2"
        case .runtime: "gearshape.2"
        }
    }

    public static func storeState(_ entry: Schemas.StoreEntry) -> String {
        switch entry.state {
        case .pending:
            switch entry.waitingReason {
            case .offline: "Waiting for internet"
            case .window: "Waiting for its download window"
            case .queuePaused: "Queue paused"
            case .concurrency: "Queued"
            case .dockOffline: "Drive offline"
            case nil: "Pending"
            }
        case .stowing: "Stowing"
        case .ready: entry.freshness == .overdue ? "Overdue" : entry.freshness == .due ? "Due" : "Ready"
        case .updating: "Resupplying"
        case .failed: "Failed"
        case .removing: "Removing"
        case .offline: "Drive offline"
        }
    }

    public static func jobKind(_ kind: Schemas.JobKind) -> String {
        switch kind {
        case .stow: "Stores"
        case .resupply: "Resupply"
        case .verify: "Verify"
        case .move: "Move"
        case .remove: "Remove"
        }
    }

    public static func phase(_ phase: Schemas.JobPhase) -> String {
        switch phase {
        case .check: "Checking for updates"
        case .stowPlan: "Pre-flight"
        case .download: "Downloading"
        case .verify: "Verifying"
        case .build: "Building"
        case .activate: "Activating"
        case .health: "Health check"
        case .cleanup: "Cleaning up"
        }
    }

    public static func connectivity(_ state: Schemas.ConnectivityState) -> String {
        switch state {
        case .online: "Online"
        case .degraded: "Internet degraded"
        case .captive: "Behind a sign-in page"
        case .offline: "Internet down"
        case .noNetwork: "No network"
        }
    }

    public static func service(_ state: Schemas.ServiceState) -> String {
        switch state {
        case .stopped: "Stopped"
        case .starting: "Starting"
        case .running: "Running"
        case .unhealthy: "Unhealthy"
        case .failed: "Failed"
        case .stopping: "Stopping"
        case .unavailable: "Not installed"
        }
    }

    public static func seaworthyGroup(_ group: Schemas.SeaworthyCheck.GroupPayload) -> String {
        switch group {
        case .server: "Server"
        case .services: "Services"
        case .content: "Content"
        case .portal: "Portal"
        case .maps: "Maps"
        case .search: "Search"
        case .ask: "Ask"
        case .offline: "Offline"
        case .lan: "Local network"
        case .media: "Media"
        case .photos: "Photos"
        }
    }

    /// The screen a check's steps are done on, as the "Open ..." button names it.
    public static func seaworthyScreen(_ screen: Schemas.SeaworthyCheck.FixScreenPayload) -> String {
        SeaworthyDestination(screen).label
    }

    public static func seaworthyLevel(_ level: Schemas.SeaworthyLevel) -> String {
        switch level {
        case .quick: "Quick check"
        case .full: "Full check"
        case .offlineDrill: "Offline drill"
        }
    }

    public static func staleReason(_ reason: Schemas.StowPlanStaleEvent.Value2Payload.DataPayload.ReasonPayload) -> String {
        switch reason {
        case .storeChanged: "The store list changed since this stow plan was made."
        case .freeSpaceChanged: "Free space changed since this stow plan was made."
        case .manifestChanged: "The manifest was updated since this stow plan was made."
        case .dockChanged: "A drive changed since this stow plan was made."
        }
    }

    public static func suggestionSymbol(_ kind: Schemas.Suggestion.KindPayload) -> String {
        switch kind {
        case .smallerVariant: "arrow.down.right.and.arrow.up.left"
        case .lowerZoom: "minus.magnifyingglass"
        case .fewerThemes: "square.3.layers.3d.down.right"
        case .smallerRegion: "map"
        case .smallerModel: "cpu"
        case .moveDock: "externaldrive"
        case .remove: "trash"
        }
    }
}

/// The subset of ISO 8601 durations the manifest uses: `PnYnMnWnDTnHnMnS`.
public struct ISODuration: Equatable, Sendable, CustomStringConvertible {
    public var years = 0, months = 0, weeks = 0, days = 0, hours = 0, minutes = 0, seconds = 0

    public init(years: Int = 0, months: Int = 0, weeks: Int = 0, days: Int = 0, hours: Int = 0, minutes: Int = 0) {
        (self.years, self.months, self.weeks, self.days, self.hours, self.minutes) = (years, months, weeks, days, hours, minutes)
    }

    public init?(_ text: String) {
        guard text.hasPrefix("P"), text.count > 1 else { return nil }
        var number = ""
        var inTime = false
        for character in text.dropFirst() {
            if character.isNumber {
                number.append(character)
                continue
            }
            if character == "T" {
                inTime = true
                continue
            }
            guard let value = Int(number) else { return nil }
            number = ""
            switch (character, inTime) {
            case ("Y", false): years = value
            case ("M", false): months = value
            case ("W", false): weeks = value
            case ("D", false): days = value
            case ("H", true): hours = value
            case ("M", true): minutes = value
            case ("S", true): seconds = value
            default: return nil
            }
        }
        if !number.isEmpty { return nil }
    }

    public var isoString: String {
        var text = "P"
        if years > 0 { text += "\(years)Y" }
        if months > 0 { text += "\(months)M" }
        if weeks > 0 { text += "\(weeks)W" }
        if days > 0 { text += "\(days)D" }
        if hours > 0 || minutes > 0 || seconds > 0 {
            text += "T"
            if hours > 0 { text += "\(hours)H" }
            if minutes > 0 { text += "\(minutes)M" }
            if seconds > 0 { text += "\(seconds)S" }
        }
        return text == "P" ? "PT0S" : text
    }

    public var description: String {
        let parts: [(Int, String)] = [
            (years, "year"), (months, "month"), (weeks, "week"), (days, "day"), (hours, "hour"), (minutes, "minute"),
            (seconds, "second"),
        ]
        let words = parts.filter { $0.0 > 0 }.map { $0.0 == 1 ? "1 \($0.1)" : "\($0.0) \($0.1)s" }
        return words.isEmpty ? "0 seconds" : words.joined(separator: " ")
    }

    /// "daily", "weekly", "every 6 hours".
    public static func everyPhrase(_ text: String) -> String {
        switch text {
        case "P1D": return "daily"
        case "P7D", "P1W": return "weekly"
        case "P1M": return "monthly"
        case "PT1H": return "hourly"
        default: return "every " + (ISODuration(text)?.description ?? text)
        }
    }
}

extension String {
    var lowercasedFirst: String { prefix(1).lowercased() + dropFirst() }
}
