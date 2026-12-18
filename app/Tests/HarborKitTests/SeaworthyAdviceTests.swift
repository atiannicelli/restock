import Foundation
import HarborAPI
import HarborKit
import HarborMock
import Testing

typealias Check = Schemas.SeaworthyCheck

func check(
    _ id: String = "server.x", _ result: Check.ResultPayload = .fail, message: String? = "raw error", fix: String? = nil,
    action: Check.FixActionPayload? = nil, impact: String? = nil, steps: [String]? = nil, screen: Check.FixScreenPayload? = nil,
    subject: Schemas.Subject? = nil
) -> Check {
    Check(
        id: id, group: .server, title: id, result: result, message: message, fix: fix, fixAction: action, impact: impact,
        steps: steps, fixScreen: screen, subject: subject)
}

func check(
    _ result: Check.ResultPayload, message: String? = "raw error", fix: String? = nil, action: Check.FixActionPayload? = nil,
    impact: String? = nil, steps: [String]? = nil, screen: Check.FixScreenPayload? = nil, subject: Schemas.Subject? = nil
) -> Check {
    check("server.x", result, message: message, fix: fix, action: action, impact: impact, steps: steps, screen: screen, subject: subject)
}

func run(_ checks: [Check], level: Schemas.SeaworthyLevel = .quick) -> Schemas.SeaworthyRun {
    Schemas.SeaworthyRun(
        id: "rdy_1", level: level, state: .failed, startedAt: Date(), checks: checks,
        summary: .init(pass: 0, warn: 0, fail: 0, skipped: 0))
}

@Suite struct SeaworthyAdviceTests {
    @Test(arguments: [
        (Check.FixScreenPayload.services, "Services"), (.stores, "Stores"), (.storage, "Storage"), (.sharing, "Sharing"),
        (.media, "Media settings"), (.photos, "Photos settings"),
    ])
    func labelsEveryScreen(screen: Check.FixScreenPayload, label: String) {
        #expect(Format.seaworthyScreen(screen) == label)
        #expect(SeaworthyDestination(screen).buttonTitle == "Open \(label)")
    }

    @Test func destinationPrefersFixScreen() {
        let subject = Schemas.Subject(storeId: "st_1")
        #expect(SeaworthyAdvice.destination(check(screen: .sharing, subject: subject)) == .sharing)
        #expect(SeaworthyAdvice.destination(check(screen: .media)) == .mediaSettings)
        #expect(SeaworthyAdvice.destination(check(screen: .photos)) == .photosSettings)
    }

    @Test func destinationFallsBackToTheSubject() {
        #expect(SeaworthyAdvice.destination(check(subject: .init(serviceId: .kiwix))) == .services)
        #expect(SeaworthyAdvice.destination(check(subject: .init(storeId: "st_1"))) == .stores)
        #expect(SeaworthyAdvice.destination(check(subject: .init(dockId: "dk_1"))) == .storage)
        #expect(SeaworthyAdvice.destination(check()) == nil)
    }

    @Test func passingAndSkippedChecksOfferNothing() {
        for result in [Check.ResultPayload.pass, .skipped] {
            let c = check(result, fix: "x", action: .autorestart, impact: "i", steps: ["a"], screen: .services)
            #expect(SeaworthyAdvice.destination(c) == nil)
            #expect(SeaworthyAdvice.fixAction(c) == nil)
            #expect(SeaworthyAdvice.impact(c) == nil)
            #expect(SeaworthyAdvice.todo(c).items.isEmpty)
        }
    }

    @Test func fixActionOnlyWhenTheHelperCanApplyIt() {
        #expect(SeaworthyAdvice.fixAction(check(.warn, action: .automount)) == .automount)
        #expect(SeaworthyAdvice.fixAction(check(.fail)) == nil)
    }

    @Test func stepsAreNumberedAndFixStandsInWithoutThem() {
        let withSteps = SeaworthyAdvice.todo(check(fix: "one", steps: ["one", "two"]))
        #expect(withSteps.items == ["one", "two"])
        #expect(withSteps.numbered)
        let older = SeaworthyAdvice.todo(check(fix: "sudo pmset -a sleep 0"))
        #expect(older.items == ["sudo pmset -a sleep 0"])
        #expect(!older.numbered)
        #expect(SeaworthyAdvice.todo(check(steps: [])).items.isEmpty)
    }

    @Test func messageIsDemotedOnlyWhenThereIsGuidanceToPutFirst() {
        #expect(!SeaworthyAdvice.demotesMessage(check(fix: "sudo x")))
        #expect(SeaworthyAdvice.demotesMessage(check(impact: "Nothing works.")))
        #expect(SeaworthyAdvice.demotesMessage(check(steps: ["Do it."])))
        #expect(!SeaworthyAdvice.demotesMessage(check(impact: "")))
    }

    @Test func problemsListFailuresBeforeWarnings() {
        let r = run([
            check("a", .warn), check("b", .pass), check("c", .fail), check("d", .skipped), check("e", .warn), check("f", .fail),
        ])
        #expect(SeaworthyAdvice.problems(in: r).map(\.id) == ["c", "f", "a", "e"])
        #expect(SeaworthyAdvice.attentionSummary(r) == "2 failed, 2 warnings")
    }

    @Test func attentionSummaryUsesTheSingular() {
        #expect(SeaworthyAdvice.attentionSummary(run([check("a", .warn)])) == "1 warning")
        #expect(SeaworthyAdvice.attentionSummary(run([check("a", .fail)])) == "1 failed")
        #expect(SeaworthyAdvice.attentionSummary(run([check("a", .pass)])) == nil)
    }

    @Test func drillsAreNotRerunAfterAFix() {
        #expect(SeaworthyAdvice.rerunLevel(run([], level: .quick)) == .quick)
        #expect(SeaworthyAdvice.rerunLevel(run([], level: .full)) == .full)
        #expect(SeaworthyAdvice.rerunLevel(run([], level: .offlineDrill)) == nil)
    }
}

@MainActor
@Suite struct SeaworthyFixModelTests {
    private func model(
        helper: FakePrivilegedHelper = FakePrivilegedHelper(), _ name: String = #function
    ) async throws -> SeaworthyFixModel {
        let store = try await connectedStore(fresh: true, helper: helper)
        let daemon = daemonController(.enabled, helper: helper, defaults: scratchDefaults(name))
        return SeaworthyFixModel(store: store, daemon: daemon, appVersion: "1")
    }

    @Test func appliesTheActionThroughTheHelperAndRunsAgain() async throws {
        let helper = FakePrivilegedHelper()
        let model = try await model(helper: helper)
        let c = check("automount", .warn, action: .automount)
        await model.fix(c, in: run([c], level: .full))
        #expect(helper.calls == [.apply("automount")])
        #expect(model.applied.contains("automount"))
        #expect(model.errors.isEmpty)
        #expect(model.fixing == nil)
        #expect(model.store.seaworthy?.full != nil)
    }

    @Test func keepsTheErrorInlineWhenTheHelperFails() async throws {
        let helper = FakePrivilegedHelper(failure: "pmset said no")
        let model = try await model(helper: helper)
        let c = check("sleep", .fail, action: .noSleep)
        await model.fix(c, in: run([c]))
        #expect(model.errors["sleep"] == "pmset said no")
        #expect(!model.applied.contains("sleep"))
        #expect(model.store.lastError == nil)
        #expect(model.store.seaworthy?.quick == nil)
    }

    @Test func confirmsTheFixedAddressWithHarbord() async throws {
        let helper = FakePrivilegedHelper()
        let model = try await model(helper: helper)
        #expect(model.store.lanSettings?.fixedAddressConfirmed == false)
        let c = check("server.fixed_address", .warn, action: .confirmFixedAddress)
        await model.fix(c, in: run([c]))
        #expect(helper.calls.isEmpty)
        #expect(model.store.lanSettings?.fixedAddressConfirmed == true)
        #expect(model.applied.contains("server.fixed_address"))
    }

    @Test func doesNothingForACheckWithoutAnAction() async throws {
        let helper = FakePrivilegedHelper()
        let model = try await model(helper: helper)
        let c = check("ups", .warn)
        await model.fix(c, in: run([c]))
        #expect(helper.calls.isEmpty)
        #expect(model.applied.isEmpty)
    }
}
