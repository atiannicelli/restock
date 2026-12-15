import Foundation
import OpenAPIRuntime
import HarborAPI


/// The manifest the mock serves, built from `Fixtures/catalog.json` by `packaging/catalog/build_catalog.py`.
public struct MockManifest: Sendable {
    public struct LoadoutDefinition: Decodable, Sendable {
        public struct Entry: Decodable, Sendable {
            public var item: String
            public var variant: String?
            public var params: OpenAPIObjectContainer?
            public var schedule: Schemas.CatalogSchedule?
        }

        public var id: String
        public var title: String
        public var summary: String
        public var description: String?
        public var phase: Schemas.Phase
        public var driveBytes: Int64
        public var targetBytes: Int64
        public var items: [Entry]

        enum CodingKeys: String, CodingKey {
            case id, title, summary, description, phase, items
            case driveBytes = "drive_bytes"
            case targetBytes = "target_bytes"
        }
    }

    struct File: Decodable {
        var version: String
        var builtAt: Date
        var commit: String?
        var supplies: [Schemas.Schema]
        var loadouts: [LoadoutDefinition]

        enum CodingKeys: String, CodingKey {
            case version, commit
            case supplies = "items"
            case loadouts = "kits"
            case builtAt = "built_at"
        }
    }

    public var version: String
    public var builtAt: Date
    public var commit: String?
    public var supplies: [Schemas.Schema]
    public var loadouts: [LoadoutDefinition]
    private var index: [String: Int]

    public init(data: Data) throws {
        let file = try MockFixtures.decoder(shift: 0).decode(File.self, from: data)
        version = file.version
        builtAt = file.builtAt
        commit = file.commit
        supplies = file.supplies
        loadouts = file.loadouts
        index = Dictionary(uniqueKeysWithValues: file.supplies.enumerated().map { ($1.id, $0) })
    }

    public static func bundled() throws -> MockManifest {
        try MockManifest(data: Data(contentsOf: MockFixtures.url("catalog")))
    }

    public func supply(_ id: String) -> Schemas.Schema? {
        index[id].map { supplies[$0] }
    }

    public static let categoryTitles: [Schemas.CatalogCategory: (String, String)] = [
        .reference: ("Reference", "Encyclopedias, dictionaries and travel guides."),
        .medical: ("Medical", "Medical references, drug information and first aid."),
        .survival: ("Survival", "Preparedness, outdoor skills and emergency guides."),
        .foodAgriculture: ("Food and farming", "Growing, preserving and cooking food."),
        .repairDiy: ("Repair and DIY", "Repair guides and practical workshops."),
        .education: ("Education", "Courses, textbooks and simulations."),
        .books: ("Books", "Public-domain books and practical libraries."),
        .computing: ("Computing", "Programming documentation and Q&A."),
        .communications: ("Communications", "Radio, mesh networking and messaging."),
        .language: ("Language", "Translation and language learning."),
        .maps: ("Maps", "Offline maps and address search."),
        .media: ("Media", "Video and audio libraries."),
        .ai: ("AI models", "Local models for Ask."),
        .apps: ("Apps", "Installers for phones and computers."),
        .runtime: ("Runtimes", "Programs that serve your library."),
    ]
}

/// Loads fixtures and shifts their timestamps so the scenario always looks recent.
public enum MockFixtures {
    /// The time the fixtures were written against. Every timestamp moves by the same amount, to keep `now` at the
    /// anchor.
    public static let anchor = try! Date("2026-12-05T18:00:00Z", strategy: .iso8601)

    static func url(_ name: String) throws -> URL {
        guard let url = Bundle.module.url(forResource: name, withExtension: "json", subdirectory: "Fixtures") else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSFilePathErrorKey: "Fixtures/\(name).json"])
        }
        return url
    }

    public static func decoder(shift: TimeInterval) -> JSONDecoder {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let text = try decoder.singleValueContainer().decode(String.self)
            return try RFC3339DateTranscoder().decode(text).addingTimeInterval(shift)
        }
        return decoder
    }

    public static var encoder: JSONEncoder {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(try RFC3339DateTranscoder().encode(date))
        }
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return encoder
    }

    /// The scenario in `Fixtures/state.json`, with `now` mapped to the anchor.
    public static func state(now: Date = Date(), fresh: Bool = false) throws -> MockState {
        let data = try Data(contentsOf: url("state"))
        var state = try decoder(shift: now.timeIntervalSince(anchor)).decode(MockState.self, from: data)
        state.checkTemplate = state.seaworthyRuns.first { $0.level == .full }?.checks ?? []
        if fresh { state.resetForOnboarding() }
        return state
    }
}

/// Everything the mock daemon knows, in the contract's own types.
public struct MockState: Decodable, Sendable {
    public var system: Schemas.System
    public var settings: Schemas.Settings
    public var docks: [Schemas.Dock]
    public var stores: [Schemas.StoreEntry]
    public var jobs: [Schemas.Job]
    public var services: [Schemas.Service]
    public var alerts: [Schemas.Alert]
    public var lan: Schemas.LanState
    public var lanSettings: Schemas.LanSettings
    public var connectivity: Schemas.Connectivity
    public var seaworthyRuns: [Schemas.SeaworthyRun]
    public var stowPlans: [Schemas.StowPlan] = []
    /// The checks every seaworthiness run reports, kept when a fresh first run clears the logbook.
    public var checkTemplate: [Schemas.SeaworthyCheck] = []
    public var queuePaused = false
    public var bandwidthBps = 11_800_000

    enum CodingKeys: String, CodingKey {
        case system, settings, docks, stores, jobs, services, alerts, lan, connectivity
        case lanSettings = "lan_settings"
        case seaworthyRuns = "seaworthy_runs"
    }

    /// A first run: drives not yet chosen, nothing stowed and setup not completed.
    mutating func resetForOnboarding() {
        system.setupCompletedAt = nil
        settings.setupCompletedAt = nil
        stores = []
        jobs = []
        alerts = []
        seaworthyRuns = []
        lanSettings.fixedAddressConfirmed = false
        lanSettings.fixedAddressIpv4 = nil
        lan.network?.value1.home = false
        for index in docks.indices {
            docks[index].entryCount = 0
            docks[index].storesUsedBytes = 0
            if docks[index].kind == .external {
                docks[index].adopted = false
                docks[index].primary = false
            } else {
                docks[index].primary = true
            }
        }
        for index in services.indices where services[index].id == .search || services[index].id == .kiwix {
            services[index].state = .stopped
            services[index].stateReason = "Nothing is stowed yet."
        }
    }
}
