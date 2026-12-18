import Foundation
import OpenAPIRuntime
import HarborAPI

// MARK: Seaworthiness

extension MockAdminAPI {
    static let disconnectPrompt = "Unplug the cable between your router and modem, then choose Continue."
    static let reconnectPrompt = "Reconnect the internet, then choose Continue."

    func runIndex(_ id: String) -> Int? { state.seaworthyRuns.firstIndex { $0.id == id } }

    var runningRun: Schemas.SeaworthyRun? {
        state.seaworthyRuns.first { $0.state == .running || $0.state == .waitingForUser }
    }

    /// The checks a run of this level would make, taken from the fixture's last full run.
    func checks(for level: Schemas.SeaworthyLevel) -> [Schemas.SeaworthyCheck] {
        let template = state.checkTemplate
        var checks: [Schemas.SeaworthyCheck]
        switch level {
        case .quick: checks = template.filter { [.server, .services, .content].contains($0.group) }
        case .full: checks = template
        case .offlineDrill: checks = template.filter { $0.group != .server }
        }
        for index in checks.indices {
            if let service = checks[index].id.split(separator: "-").last,
               checks[index].group == .services,
               let running = state.services.first(where: { $0.id.rawValue == service }) {
                checks[index].result = running.state == .running ? .pass : .fail
                checks[index].message = running.state == .running ? nil : running.stateReason
                if running.state != .running {
                    // Mirrors harbord/internal/seaworthy/guide.go for a service that isn't running.
                    checks[index].impact = "\(running.title) won't work for anyone until it's running."
                    checks[index].steps = [
                        "On the Status screen, under Services, choose Restart next to \(running.title) (Start if it's stopped).",
                        "If it stops again, its log is in /Library/Logs/SnugHarbor; the last lines usually say why.",
                        "Run the check again.",
                    ]
                    checks[index].fixScreen = .services
                    checks[index].subject = .init(serviceId: running.id)
                    checks[index].fix = checks[index].fix ?? checks[index].steps?.first
                }
            }
            if checks[index].group == .lan {
                checks[index].result = state.lan.sharing ? .pass : .skipped
                checks[index].message = state.lan.sharing
                    ? "Answered on \(state.lan.urls.first ?? "the LAN")." : "Sharing is off."
            }
        }
        if let index = checks.firstIndex(where: { $0.id == Self.fixedAddressCheck }) {
            checks[index] = fixedAddressCheck()
        }
        if level == .offlineDrill {
            checks.append(.init(
                id: "offline.reachability", group: .offline, title: "No internet during the drill",
                result: state.connectivity.state == .online ? .fail : .pass,
                message: state.connectivity.state == .online ? "The internet was still reachable." : nil))
        }
        return checks
    }

    static let fixedAddressCheck = "server.fixed_address"

    /// Passes when the confirmed reservation still matches the Mac's address; the mock has no manual addresses.
    func fixedAddressCheck() -> Schemas.SeaworthyCheck {
        let settings = state.lanSettings
        guard let ip = currentIPv4 else {
            return .init(
                id: Self.fixedAddressCheck, group: .server, title: "Fixed address", result: .skipped,
                message: "Couldn't read this Mac's address.")
        }
        if settings.fixedAddressConfirmed, let confirmed = settings.fixedAddressIpv4, confirmed == ip {
            return .init(
                id: Self.fixedAddressCheck, group: .server, title: "Fixed address", result: .pass,
                message: "Your router reserves \(confirmed) for this Mac.")
        }
        let changed = settings.fixedAddressConfirmed ? settings.fixedAddressIpv4 : nil
        return .init(
            id: Self.fixedAddressCheck, group: .server, title: "Fixed address", result: .warn,
            message: changed.map { "This Mac's address changed from \($0) to \(ip) since you confirmed the reservation." }
                ?? "Your router assigns \(ip) to this Mac and could change it.",
            fix: changed == nil
                ? "Add a DHCP reservation for this Mac in your router, then confirm it."
                : "Check the DHCP reservation in your router, then confirm the new address.",
            fixAction: .confirmFixedAddress,
            impact: "If your router hands this Mac a new address, bookmarks, QR codes and phones pointed at the old address stop working. The harbor.local name still works for most devices.",
            steps: [
                "Open your router's settings and add a DHCP reservation for this Mac so it always gets the same address.",
                "Come back to the Sharing screen and choose I've reserved it.",
                "Run the check again.",
            ],
            fixScreen: .sharing)
    }

    static func summary(_ checks: [Schemas.SeaworthyCheck]) -> Schemas.SeaworthyRun.SummaryPayload {
        .init(
            pass: checks.filter { $0.result == .pass }.count, warn: checks.filter { $0.result == .warn }.count,
            fail: checks.filter { $0.result == .fail }.count, skipped: checks.filter { $0.result == .skipped }.count)
    }

    func finish(run index: Int) {
        let checks = checks(for: state.seaworthyRuns[index].level)
        let summary = Self.summary(checks)
        state.seaworthyRuns[index].checks = checks
        state.seaworthyRuns[index].summary = summary
        state.seaworthyRuns[index].state = summary.fail > 0 ? .failed : summary.warn > 0 ? .warned : .passed
        state.seaworthyRuns[index].step = state.seaworthyRuns[index].level == .offlineDrill ? .done : nil
        state.seaworthyRuns[index].prompt = nil
        state.seaworthyRuns[index].finishedAt = Date()
        publish(.seaworthy_updated, state.seaworthyRuns[index])
        if summary.fail > 0 {
            raise(.seaworthyFailed, .warning, "Seaworthy check found problems",
                  "\(summary.fail) checks failed. Open Status to see what to fix.")
        }
    }

    func setStep(_ id: String, _ step: Schemas.SeaworthyRun.StepPayload, prompt: String? = nil) {
        guard let index = runIndex(id) else { return }
        state.seaworthyRuns[index].step = step
        state.seaworthyRuns[index].prompt = prompt
        state.seaworthyRuns[index].state = prompt == nil ? .running : .waitingForUser
        publish(.seaworthy_updated, state.seaworthyRuns[index])
    }

    /// Walks the drill from "offline" to the reconnect prompt: wait for the internet to drop, turn sharing on, check.
    func driveDrill(_ id: String) async {
        let pause: Duration = options.tick == nil ? .zero : .seconds(2)
        setStep(id, .waitingOffline)
        setConnectivity(false)
        if pause > .zero { try? await Task.sleep(for: pause) }
        guard runIndex(id).map({ state.seaworthyRuns[$0].state == .running }) == true else { return }
        setStep(id, .waitingSharing)
        if !state.lan.sharing && autoShares {
            share(true, by: .auto)
            raise(.sharingAutoEnabled, .info, "Sharing turned on", "The internet is down, so Snug Harbor is now on the LAN.")
        }
        if pause > .zero { try? await Task.sleep(for: pause) }
        guard runIndex(id).map({ state.seaworthyRuns[$0].state == .running }) == true else { return }
        setStep(id, .checking)
        if let index = runIndex(id) {
            state.seaworthyRuns[index].checks = checks(for: .offlineDrill)
            state.seaworthyRuns[index].summary = Self.summary(state.seaworthyRuns[index].checks)
        }
        if pause > .zero { try? await Task.sleep(for: pause) }
        guard runIndex(id).map({ state.seaworthyRuns[$0].state == .running }) == true else { return }
        setStep(id, .reconnect, prompt: Self.reconnectPrompt)
    }

    public func getSeaworthy(_ input: Operations.GetSeaworthy.Input) async throws -> Operations.GetSeaworthy.Output {
        let finished = state.seaworthyRuns.filter { $0.finishedAt != nil }
        return .ok(.init(body: .json(.init(
            quick: finished.first { $0.level == .quick }, full: finished.first { $0.level == .full },
            offlineDrill: finished.first { $0.level == .offlineDrill }, running: runningRun))))
    }

    public func runSeaworthy(_ input: Operations.RunSeaworthy.Input) async throws -> Operations.RunSeaworthy.Output {
        if let running = runningRun {
            return .conflict(Self.conflict(Self.problem(
                "seaworthy_running", 409, "A check is already running", runId: running.id)))
        }
        guard case .json(let body) = input.body else { return .conflict(Self.conflict(Self.problem("bad_request", 400, "Expected JSON"))) }
        let drill = body.level == .offlineDrill
        let run = Schemas.SeaworthyRun(
            id: newId("rdy"), level: body.level, state: drill ? .waitingForUser : .running,
            step: drill ? .disconnect : nil, prompt: drill ? Self.disconnectPrompt : nil, startedAt: Date(),
            checks: [], summary: .init(pass: 0, warn: 0, fail: 0, skipped: 0))
        state.seaworthyRuns.insert(run, at: 0)
        publish(.seaworthy_updated, run)
        if !drill {
            if options.tick == nil {
                finish(run: 0)
            } else {
                Task { [weak self] in
                    try? await Task.sleep(for: .seconds(2))
                    await self?.finishRun(run.id)
                }
            }
        }
        return .accepted(.init(body: .json(state.seaworthyRuns.first { $0.id == run.id } ?? run)))
    }

    func finishRun(_ id: String) {
        guard let index = runIndex(id), state.seaworthyRuns[index].state == .running else { return }
        finish(run: index)
    }

    public func listSeaworthyRuns(_ input: Operations.ListSeaworthyRuns.Input) async throws -> Operations.ListSeaworthyRuns.Output {
        let runs = state.seaworthyRuns.filter { run in input.query.level.map { $0 == run.level } ?? true }
        return .ok(.init(body: .json(.init(runs: Array(runs.prefix(input.query.limit ?? 20))))))
    }

    public func getSeaworthyRun(_ input: Operations.GetSeaworthyRun.Input) async throws -> Operations.GetSeaworthyRun.Output {
        guard let index = runIndex(input.path.runId) else { return .notFound(Self.notFound("seaworthiness run")) }
        return .ok(.init(body: .json(state.seaworthyRuns[index])))
    }

    public func continueSeaworthyRun(_ input: Operations.ContinueSeaworthyRun.Input) async throws -> Operations.ContinueSeaworthyRun.Output {
        guard let index = runIndex(input.path.runId) else { return .notFound(Self.notFound("seaworthiness run")) }
        let run = state.seaworthyRuns[index]
        guard run.finishedAt == nil else {
            return .conflict(Self.conflict(Self.problem(
                "seaworthy_finished", 409, "Run already finished", detail: "This run ended as \(run.state.rawValue).", runId: run.id)))
        }
        guard run.state == .waitingForUser else {
            return .conflict(Self.conflict(Self.problem(
                "seaworthy_not_waiting", 409, "Not waiting for you", detail: "This run is \(run.state.rawValue).", runId: run.id)))
        }
        switch run.step {
        case .disconnect:
            if options.tick == nil {
                await driveDrill(run.id)
            } else {
                setStep(run.id, .waitingOffline)
                Task { [weak self] in await self?.driveDrill(run.id) }
            }
        case .reconnect:
            setConnectivity(true)
            if state.lan.enabledBy == .auto && state.lanSettings.autoDisable { share(false, by: .auto) }
            finish(run: index)
        default:
            break
        }
        return .accepted(.init(body: .json(state.seaworthyRuns[index])))
    }

    public func cancelSeaworthyRun(_ input: Operations.CancelSeaworthyRun.Input) async throws -> Operations.CancelSeaworthyRun.Output {
        guard let index = runIndex(input.path.runId) else { return .notFound(Self.notFound("seaworthiness run")) }
        guard state.seaworthyRuns[index].finishedAt == nil else {
            return .conflict(Self.conflict(Self.problem(
                "seaworthy_finished", 409, "Run already finished", runId: state.seaworthyRuns[index].id)))
        }
        state.seaworthyRuns[index].state = .cancelled
        state.seaworthyRuns[index].prompt = nil
        state.seaworthyRuns[index].finishedAt = Date()
        if state.connectivity.state != .online { setConnectivity(true) }
        publish(.seaworthy_updated, state.seaworthyRuns[index])
        return .accepted(.init(body: .json(state.seaworthyRuns[index])))
    }
}

// MARK: AI

extension MockAdminAPI {
    var modelBudget: Int64 {
        MockStowPlanner.modelBudget(
            memoryBytes: state.system.host.memoryBytes, gpuWorkingSetBytes: state.system.host.gpuWorkingSetBytes)
    }

    var aiModels: [Schemas.AiModel] {
        state.stores.compactMap { entry in
            guard entry.state == .ready || entry.state == .updating, let item = manifest.supply(entry.supplyId),
                  let model = item.model, let variant = item.variants.first(where: { $0.id == entry.variant })
            else { return nil }
            let ram = Int64(variant.ramBytes ?? variant.approxBytes)
            return Schemas.AiModel(
                storeId: entry.id, supplyId: item.id, variant: variant.id,
                ollamaName: "\(item.id.replacingOccurrences(of: "ollama-", with: "")):\(variant.id)",
                family: model.family,
                capabilities: model.capabilities.compactMap { .init(rawValue: $0.rawValue) },
                roles: model.roles.compactMap { .init(rawValue: $0.rawValue) },
                contextLength: model.contextLength, ramBytes: ram,
                fit: MockStowPlanner.modelFit(ramBytes: ram, budget: modelBudget),
                loaded: aiSettings.chatModel?.value1 == entry.id)
        }
    }

    public func getAi(_ input: Operations.GetAi.Input) async throws -> Operations.GetAi.Output {
        let ollama = state.services.first { $0.id == .ollama }
        let models = aiModels
        let ollamaUp = ollama?.state == .running
        let reason: Schemas.AiState.AskPayload.ReasonPayload? =
            !ollamaUp ? .ollamaDown
            : aiSettings.chatModel == nil ? .noModel
            : models.first(where: { $0.storeId == aiSettings.chatModel?.value1 })?.capabilities.contains(.tools) == false
                ? .noToolsModel : nil
        return .ok(.init(body: .json(.init(
            ollama: .init(state: ollama?.state ?? .unavailable, version: ollama?.version, gpu: true),
            memoryBytes: state.system.host.memoryBytes, gpuBudgetBytes: modelBudget, models: models,
            chatModel: aiSettings.chatModel.map { .init(value1: $0.value1) },
            embeddingModel: aiSettings.embeddingModel, visionModel: aiSettings.visionModel.map { .init(value1: $0.value1) },
            ask: .init(available: reason == nil, reason: reason, queueDepth: 0, sessions: 0)))))
    }

    public func getAiSettings(_ input: Operations.GetAiSettings.Input) async throws -> Operations.GetAiSettings.Output {
        .ok(.init(body: .json(aiSettings)))
    }

    public func updateAiSettings(_ input: Operations.UpdateAiSettings.Input) async throws -> Operations.UpdateAiSettings.Output {
        guard case .json(let patch) = input.body else { return .unprocessableContent(Self.invalid("", "Expected JSON.")) }
        let models = aiModels
        var settings = aiSettings
        func model(_ id: String, role: Schemas.AiModel.RolesPayloadPayload, pointer: String) -> Bool {
            models.contains { $0.storeId == id && $0.roles.contains(role) }
        }
        switch patch.chatModel {
        case .StoreId(let id):
            guard model(id, role: .ask, pointer: "/chat_model") else {
                return .unprocessableContent(Self.invalid("/chat_model", "That isn't a stowed chat model."))
            }
            settings.chatModel = .init(value1: id)
        case .ExplicitNull: settings.chatModel = nil
        case nil: break
        }
        switch patch.embeddingModel {
        case .StoreId(let id):
            guard model(id, role: .embedding, pointer: "/embedding_model") else {
                return .unprocessableContent(Self.invalid("/embedding_model", "That isn't a stowed embedding model."))
            }
            settings.embeddingModel = id
        case .ExplicitNull: settings.embeddingModel = nil
        case nil: break
        }
        switch patch.visionModel {
        case .StoreId(let id):
            guard model(id, role: .vision, pointer: "/vision_model") else {
                return .unprocessableContent(Self.invalid("/vision_model", "That isn't a stowed vision model."))
            }
            settings.visionModel = .init(value1: id)
        case .ExplicitNull: settings.visionModel = nil
        case nil: break
        }
        if let keepAlive = patch.keepAlive { settings.keepAlive = keepAlive }
        if let rounds = patch.maxToolRounds {
            guard (1...20).contains(rounds) else {
                return .unprocessableContent(Self.invalid("/max_tool_rounds", "Choose 1 to 20."))
            }
            settings.maxToolRounds = rounds
        }
        if let queue = patch.maxQueue { settings.maxQueue = queue }
        if let allow = patch.allowUploads { settings.allowUploads = allow }
        if let max = patch.uploadMaxBytes { settings.uploadMaxBytes = max }
        if let perSession = patch.uploadsPerSession { settings.uploadsPerSession = perSession }
        if let days = patch.sessionRetentionDays { settings.sessionRetentionDays = days }
        switch patch.contextLength {
        case .case1(let length): settings.contextLength = length
        case .ExplicitNull: settings.contextLength = nil
        case nil: break
        }
        switch patch.extraInstructions {
        case .case1(let text): settings.extraInstructions = text
        case .ExplicitNull: settings.extraInstructions = nil
        case nil: break
        }
        aiSettings = settings
        return .ok(.init(body: .json(settings)))
    }

    public func getAiRecommendations(_ input: Operations.GetAiRecommendations.Input) async throws -> Operations.GetAiRecommendations.Output {
        let budget = modelBudget
        var recommendations: [Schemas.AiRecommendations.RecommendationsPayloadPayload] = []
        for item in manifest.supplies where item.model != nil && item.phase == .mvp {
            guard let model = item.model else { continue }
            for roleValue in model.roles {
                guard let role = Schemas.AiRecommendations.RecommendationsPayloadPayload.RolePayload(rawValue: roleValue.rawValue)
                else { continue }
                let fitting = item.variants.filter {
                    MockStowPlanner.modelFit(ramBytes: Int64($0.ramBytes ?? $0.approxBytes), budget: budget) == .fits
                }
                let best = fitting.max { ($0.ramBytes ?? 0) < ($1.ramBytes ?? 0) }
                for variant in item.variants {
                    let ram = Int64(variant.ramBytes ?? variant.approxBytes)
                    let fit = MockStowPlanner.modelFit(ramBytes: ram, budget: budget)
                    recommendations.append(.init(
                        supplyId: item.id, variant: variant.id, title: "\(item.title) \(variant.title)", role: role,
                        ramBytes: ram, approxBytes: Int64(variant.approxBytes), fit: fit,
                        recommended: variant.id == best?.id,
                        stowed: state.stores.contains { $0.supplyId == item.id && $0.variant == variant.id },
                        reason: variant.id == best?.id ? "The largest \(item.title) that fits this Mac's memory." : nil))
                }
            }
        }
        return .ok(.init(body: .json(.init(memoryBytes: state.system.host.memoryBytes, gpuBudgetBytes: budget, recommendations: recommendations))))
    }

    public func listDocuments(_ input: Operations.ListDocuments.Input) async throws -> Operations.ListDocuments.Output {
        .ok(.init(body: .json(.init(documents: []))))
    }

    public func uploadDocument(_ input: Operations.UploadDocument.Input) async throws -> Operations.UploadDocument.Output {
        guard aiSettings.embeddingModel != nil else {
            return .conflict(Self.conflict(Self.problem(
                "embedding_model_missing", 409, "No embedding model",
                detail: "Stow an embedding model before adding documents.")))
        }
        let (status, payload) = Self.notImplemented("document uploads")
        return .undocumented(statusCode: status, payload)
    }

    public func getDocument(_ input: Operations.GetDocument.Input) async throws -> Operations.GetDocument.Output {
        .notFound(Self.notFound("document"))
    }

    public func deleteDocument(_ input: Operations.DeleteDocument.Input) async throws -> Operations.DeleteDocument.Output {
        .notFound(Self.notFound("document"))
    }
}
