import Foundation
import OpenAPIRuntime

/// A failed admin API call, carrying the daemon's problem details when it sent them.
public struct APIError: Error, Sendable, Equatable, LocalizedError {
    public var status: Int
    public var problem: Components.Schemas.Problem?

    public init(status: Int, problem: Components.Schemas.Problem?) {
        self.status = status
        self.problem = problem
    }

    /// The stable `code` from the contract's problem codes, such as `stowPlan_stale`.
    public var code: String? { problem?.code }

    public var errorDescription: String? {
        guard let problem else { return "The daemon returned HTTP \(status)." }
        return problem.detail ?? problem.title
    }

    /// Builds an error from any non-success operation output.
    ///
    /// Documented error responses hold a `Problem` somewhere in their associated value; undocumented ones keep the
    /// raw body, which is decoded here when it is `application/problem+json`.
    public init(_ output: some Sendable) async {
        let (label, value) = Self.caseValue(of: output)
        if let (status, payload) = value as? (statusCode: Int, UndocumentedPayload) {
            self.init(status: status, problem: await Self.decodeProblem(payload.body))
            return
        }
        let problem = Self.findProblem(in: value)
        self.init(status: Int(problem?.status ?? Int(Self.statusCode(forCase: label))), problem: problem)
    }

    /// Returns the success value of an operation output, or throws an `APIError` carrying the daemon's problem.
    ///
    ///     let stow = try await APIError.unwrap(api.listStores()) { try $0.ok.body.json }
    public static func unwrap<Output: Sendable, Value>(
        _ output: Output,
        isolation: isolated (any Actor)? = #isolation,
        _ extract: (Output) throws -> Value
    ) async throws -> Value {
        do {
            return try extract(output)
        } catch {
            throw await APIError(output)
        }
    }

    static func decodeProblem(_ body: HTTPBody?) async -> Components.Schemas.Problem? {
        guard let body, let data = try? await Data(collecting: body, upTo: 1024 * 1024) else { return nil }
        let decoder = JSONDecoder()
        return try? decoder.decode(Components.Schemas.Problem.self, from: data)
    }

    private static func caseValue(of output: Any) -> (String, Any?) {
        let mirror = Mirror(reflecting: output)
        guard let child = mirror.children.first else { return ("\(output)", nil) }
        return (child.label ?? "", child.value)
    }

    private static func findProblem(in value: Any?, depth: Int = 0) -> Components.Schemas.Problem? {
        guard let value, depth < 6 else { return nil }
        if let problem = value as? Components.Schemas.Problem { return problem }
        for child in Mirror(reflecting: value).children {
            if let problem = findProblem(in: child.value, depth: depth + 1) { return problem }
        }
        return nil
    }

    private static func statusCode(forCase label: String) -> Int {
        switch label {
        case "badRequest": 400
        case "notFound": 404
        case "conflict": 409
        case "gone": 410
        case "contentTooLarge": 413
        case "unsupportedMediaType": 415
        case "unprocessableContent": 422
        case "badGateway": 502
        case "serviceUnavailable": 503
        default: 500
        }
    }
}
