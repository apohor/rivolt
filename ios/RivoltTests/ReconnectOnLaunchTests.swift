import XCTest
@testable import Rivolt

/// A cold launch while the server is in a switchover's maintenance window (or out of signal) keeps the session: only a 401 lands on
/// sign-in.
private final class LaunchStub: URLProtocol {
    enum Answer {
        case status(Int, body: String, retryAfter: String?)
        case offline
    }
    /// What /api/auth/me answers, in turn; once empty, 200. Every other path answers 200.
    nonisolated(unsafe) static var me: [Answer] = []
    nonisolated(unsafe) static var meCalls = 0

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        var answer = Answer.status(200, body: #"{"id":"u","username":"sam"}"#, retryAfter: nil)
        if request.url?.path == "/api/auth/me" {
            Self.meCalls += 1
            if !Self.me.isEmpty { answer = Self.me.removeFirst() }
        }
        switch answer {
        case .offline:
            client?.urlProtocol(self, didFailWithError: URLError(.notConnectedToInternet))
        case .status(let code, let body, let retryAfter):
            var headers = ["Content-Type": "application/json"]
            if let retryAfter { headers["Retry-After"] = retryAfter }
            let resp = HTTPURLResponse(url: request.url!, statusCode: code, httpVersion: nil, headerFields: headers)!
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: Data(body.utf8))
            client?.urlProtocolDidFinishLoading(self)
        }
    }
    override func stopLoading() {}
}

private final class LaunchToken: TokenStore, @unchecked Sendable {
    private let lock = NSLock()
    private var value: String? = "tok"
    var held: String? { lock.withLock { value } }
    func token(for server: URL) throws -> String? { held }
    func setToken(_ token: String, for server: URL) throws { lock.withLock { value = token } }
    func deleteToken(for server: URL) throws { lock.withLock { value = nil } }
}

@MainActor
final class ReconnectOnLaunchTests: XCTestCase {
    private static let maintenance = LaunchStub.Answer.status(503, body: #"{"error":"maintenance"}"#, retryAfter: "120")

    private func state(_ tokens: LaunchToken, me: [LaunchStub.Answer]) throws -> AppState {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [LaunchStub.self]
        LaunchStub.me = me
        LaunchStub.meCalls = 0
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "launch-tests-\(UUID().uuidString)"))
        return AppState(tokens: tokens, defaults: defaults, session: URLSession(configuration: c))
    }

    func testTheMaintenancePageIsNotASignOut() async throws {
        let tokens = LaunchToken()
        let s = try state(tokens, me: [Self.maintenance, Self.maintenance])
        var waits: [Duration] = []
        var shown: [String?] = []
        await s.bootstrap(wait: { d in waits.append(d); shown.append(s.reconnecting) })
        XCTAssertEqual(s.phase, .loggedIn(username: "sam"), "the same session, once the window is over")
        XCTAssertEqual(LaunchStub.meCalls, 3)
        XCTAssertEqual(waits, [.seconds(15), .seconds(15)], "Retry-After 120 is for a browser page; the app asks again within 15 s")
        XCTAssertEqual(shown, ["Rivolt is under maintenance. Reconnecting…", "Rivolt is under maintenance. Reconnecting…"])
        XCTAssertNil(s.reconnecting)
        XCTAssertEqual(tokens.held, "tok")
    }

    func testNoNetworkOrALoadBalancer502AsksAgainWithBackoff() async throws {
        let s = try state(LaunchToken(), me: [.offline, .status(502, body: "<html>bad gateway</html>", retryAfter: nil), .offline])
        var waits: [Duration] = []
        await s.bootstrap(wait: { waits.append($0) })
        XCTAssertEqual(s.phase, .loggedIn(username: "sam"))
        XCTAssertEqual(waits, [.seconds(2), .seconds(4), .seconds(8)])
    }

    func testA401StillLandsOnSignInWithoutWaiting() async throws {
        let tokens = LaunchToken()
        let s = try state(tokens, me: [.status(401, body: #"{"error":"unauthorized"}"#, retryAfter: nil)])
        var waits = 0
        await s.bootstrap(wait: { _ in waits += 1 })
        XCTAssertEqual(s.phase, .loggedOut)
        XCTAssertEqual(waits, 0)
        XCTAssertNil(s.reconnecting)
    }

    func testGoingToSignInFromTheSplashStandsAndKeepsTheToken() async throws {
        let tokens = LaunchToken()
        let s = try state(tokens, me: [Self.maintenance])
        await s.bootstrap(wait: { _ in s.leaveReconnecting() })
        XCTAssertEqual(s.phase, .loggedOut)
        XCTAssertEqual(LaunchStub.meCalls, 1, "no further ask once the person chose sign-in")
        XCTAssertNil(s.reconnecting)
        XCTAssertEqual(tokens.held, "tok")
    }

    func testTheDelays() {
        let m = APIError.server(status: 503, message: "maintenance", retryAfter: 120)
        XCTAssertEqual(AppState.bootstrapRetryDelay(for: m, attempt: 1), .seconds(15))
        XCTAssertEqual(AppState.bootstrapRetryDelay(for: APIError.server(status: 503, message: "x", retryAfter: 3), attempt: 9), .seconds(3))
        XCTAssertEqual(AppState.bootstrapRetryDelay(for: APIError.server(status: 503, message: "x", retryAfter: 0), attempt: 1), .seconds(1))
        let off = URLError(.timedOut)
        XCTAssertEqual((1...6).map { AppState.bootstrapRetryDelay(for: off, attempt: $0) }, [.seconds(2), .seconds(4), .seconds(8), .seconds(15), .seconds(15), .seconds(15)])
    }

    func testWhatIsTransient() {
        XCTAssertTrue(APIError.isTransient(APIError.server(status: 503, message: "maintenance", retryAfter: 120)))
        XCTAssertTrue(APIError.isTransient(APIError.server(status: 502, message: "")))
        XCTAssertTrue(APIError.isTransient(APIError.server(status: 429, message: "")))
        XCTAssertTrue(APIError.isTransient(URLError(.notConnectedToInternet)))
        XCTAssertFalse(APIError.isTransient(URLError(.cancelled)))
        XCTAssertFalse(APIError.isTransient(APIError.server(status: 401, message: "")))
        XCTAssertFalse(APIError.isTransient(APIError.server(status: 403, message: "terms_required")))
        XCTAssertFalse(APIError.isTransient(APIError.server(status: 404, message: "")))
        XCTAssertFalse(APIError.isTransient(APIError.rivianReauth))
    }
}
