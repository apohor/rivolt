import SwiftUI
import XCTest
@testable import Rivolt

/// Records what a request carried and answers with a fixed status (or fails, when nothing is set).
private final class DemoStub: URLProtocol {
    nonisolated(unsafe) static var status = 200
    nonisolated(unsafe) static var body = Data("[]".utf8)
    nonisolated(unsafe) static var seen: [URLRequest] = []

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        Self.seen.append(request)
        let resp = HTTPURLResponse(url: request.url!, statusCode: Self.status, httpVersion: nil, headerFields: nil)!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Self.body)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}

    static func reset(status: Int = 200, body: String = "[]") {
        Self.status = status
        Self.body = Data(body.utf8)
        Self.seen = []
    }
}

/// Counts every touch of the token store: the demo must make none.
private final class TokenSpy: TokenStore, @unchecked Sendable {
    private let lock = NSLock()
    private var _touches = 0
    var touches: Int { lock.withLock { _touches } }
    func token(for server: URL) throws -> String? { lock.withLock { _touches += 1 }; return "should-never-be-sent" }
    func setToken(_ token: String, for server: URL) throws { lock.withLock { _touches += 1 } }
    func deleteToken(for server: URL) throws { lock.withLock { _touches += 1 } }
}

final class DemoClientTests: XCTestCase {
    private func session() -> URLSession {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [DemoStub.self]
        return URLSession(configuration: c)
    }

    func testTheDemoGoesToItsOwnFixedAddressWithNoCredentials() async throws {
        DemoStub.reset()
        _ = try await APIClient.demo(session: session()).vehicles()
        let req = try XCTUnwrap(DemoStub.seen.first)
        XCTAssertEqual(req.url?.host, "demo.rivolt.dev")
        XCTAssertEqual(req.url?.scheme, "https")
        XCTAssertNil(req.value(forHTTPHeaderField: "Authorization"), "no sign-in goes to the demo")
        XCTAssertNil(req.value(forHTTPHeaderField: "Cookie"), "no cookie goes to the demo")
        XCTAssertEqual(DemoMode.baseURL.absoluteString, "https://demo.rivolt.dev")
    }

    func testTheDemoRefusesEveryWriteBeforeItReachesTheNetwork() async {
        DemoStub.reset()
        let client = APIClient.demo(session: session())
        do {
            try await client.dismissMilestone(vehicleID: "v", key: "k")
            XCTFail("a write went out from the demo")
        } catch {
            XCTAssertFalse(UserFacingError.words(error).isEmpty)
        }
        XCTAssertTrue(DemoStub.seen.isEmpty, "nothing was sent")
    }

    func testAPathTheDemoDoesNotServeReadsAsNotHereNeverAsAnEndedSignIn() async throws {
        DemoStub.reset(status: 401, body: #"{"error":"unauthorized"}"#)
        let demo = APIClient.demo(session: session())
        // An optional card's read: 404 is "not here" and the card is left out.
        let denied = try await demo.drain(vehicleID: "v")
        XCTAssertNil(denied)
        DemoStub.reset(status: 403)
        let forbidden = try await demo.drain(vehicleID: "v")
        XCTAssertNil(forbidden)
        // The same answer to a real client is still an ended sign-in.
        DemoStub.reset(status: 401, body: #"{"error":"unauthorized"}"#)
        let real = APIClient(baseURL: URL(string: "https://rivolt.dev")!, tokens: TokenSpy(), session: session())
        do {
            _ = try await real.drain(vehicleID: "v")
            XCTFail("a 401 should throw for a signed-in client")
        } catch APIError.server(let status, _, _) {
            XCTAssertEqual(status, 401)
        }
    }

    func testTheWordsOnTheSignInScreenAndTheAboutSheet() throws {
        XCTAssertEqual(DemoMode.caption, "Sample truck · example data")
        XCTAssertEqual(DemoMode.about, "A sample truck with made-up data. Nothing here is saved or sent to Rivian. Sign in to see your own truck.")
        let stored = try NoTokenStore().token(for: DemoMode.baseURL)
        XCTAssertNil(stored)
        XCTAssertThrowsError(try NoTokenStore().setToken("x", for: DemoMode.baseURL))
    }
}

@MainActor
final class DemoStateTests: XCTestCase {
    private func state(_ spy: TokenSpy) throws -> AppState {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "demo-tests-\(UUID().uuidString)"))
        let s = AppState(tokens: spy, defaults: defaults)
        s.setPreviewSignIn(.available)
        return s
    }

    func testOpeningAndLeavingTheDemoTouchesNoToken() throws {
        let spy = TokenSpy()
        let s = try state(spy)
        XCTAssertEqual(s.phase, .loggedOut)
        s.enterDemo()
        XCTAssertEqual(s.phase, .demo)
        XCTAssertTrue(s.isDemo)
        s.leaveDemo()
        XCTAssertEqual(s.phase, .loggedOut)
        XCTAssertFalse(s.isDemo)
        XCTAssertEqual(spy.touches, 0, "the demo reads and writes no sign-in")
    }

    func testEnteringAndLeavingTheDemoReadsThatServersDesignKeys() async throws {
        DemoStub.reset(body: #"{"features":{"design_preview":["now_v2","ios_now_v2"]}}"#)
        let cfg = URLSessionConfiguration.ephemeral
        cfg.protocolClasses = [DemoStub.self]
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "demo-tests-\(UUID().uuidString)"))
        let s = AppState(tokens: TokenSpy(), defaults: defaults, session: URLSession(configuration: cfg))
        s.setPreviewSignIn(.available)
        XCTAssertTrue(s.designPreview.isEmpty)
        s.enterDemo()
        for _ in 0..<40 where !s.designPreview.contains("ios_now_v2") { try await Task.sleep(for: .milliseconds(50)) }
        XCTAssertTrue(s.designPreview.contains("ios_now_v2"), "the signed-out demo gets the redesigned Now without a foreground")
        XCTAssertTrue(DemoStub.seen.contains { $0.url?.host == "demo.rivolt.dev" && $0.url?.path.hasSuffix("/config") == true })
        DemoStub.reset(body: #"{"features":{"design_preview":["theme_switch"]}}"#)
        s.leaveDemo()
        for _ in 0..<40 where s.designPreview.contains("ios_now_v2") { try await Task.sleep(for: .milliseconds(50)) }
        XCTAssertEqual(s.designPreview, ["theme_switch"], "leaving reads the signed-in server's keys again")
    }

    func testTheDemoShowsMilesWhateverTheAccountOrRegionHad() throws {
        DisplayUnits.apply(distance: "km", temperature: "c")
        defer { DisplayUnits.reset() }
        let s = try state(TokenSpy())
        XCTAssertTrue(DisplayUnits.distanceMetric)
        s.enterDemo()
        XCTAssertFalse(DisplayUnits.distanceMetric, "the demo is in miles, as demo.rivolt.dev is")
        XCTAssertFalse(DisplayUnits.celsius)
        s.leaveDemo()
        XCTAssertTrue(DisplayUnits.distanceMetric, "the account's pick is back once the demo closes")
        XCTAssertTrue(DisplayUnits.celsius)
    }

    func testTheDemoMapsDrawFromTheDemoServerWithNoToken() throws {
        let spy = TokenSpy()
        let s = try state(spy)
        XCTAssertEqual(s.mapServer, s.serverURL)
        s.enterDemo()
        XCTAssertEqual(s.mapServer, DemoMode.baseURL, "the signed-in server would refuse the demo's anonymous tile requests")
        XCTAssertNil(s.mapToken)
        XCTAssertEqual(spy.touches, 0, "no token is read for a demo map")
        s.leaveDemo()
        XCTAssertEqual(s.mapServer, s.serverURL)
    }

    func testSignInFromInsideTheDemoLeavesItWithoutEndingAnySession() async throws {
        let spy = TokenSpy()
        let s = try state(spy)
        s.enterDemo()
        await s.logout()
        XCTAssertEqual(s.phase, .loggedOut)
        XCTAssertEqual(spy.touches, 0, "no token was looked at or deleted")
    }

    func testTheDemoOpensOnlyFromTheSignInScreen() throws {
        let s = try state(TokenSpy())
        s.enterDemo()
        s.enterDemo()
        XCTAssertEqual(s.phase, .demo)
        s.leaveDemo()
        s.leaveDemo()
        XCTAssertEqual(s.phase, .loggedOut)
    }
}

@MainActor
final class DemoSnapshotTests: XCTestCase {
    private func render(_ name: String, _ view: some View) throws {
        Theme.registerFonts()
        for scheme in [ColorScheme.light, .dark] {
            let r = ImageRenderer(content: view.frame(width: 393).background(Theme.background).environment(\.colorScheme, scheme))
            r.scale = 3
            let image = try XCTUnwrap(r.uiImage, "\(name) did not render")
            XCTAssertGreaterThan(image.size.height, 100)
            let png = try XCTUnwrap(image.pngData())
            let file = "\(name)-\(scheme == .dark ? "dark" : "light").png"
            let attachment = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
            attachment.name = file
            attachment.lifetime = .keepAlways
            add(attachment)
            if let dir = ProcessInfo.processInfo.environment["SNAPSHOT_DIR"], !dir.isEmpty {
                try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
                try png.write(to: URL(fileURLWithPath: dir).appendingPathComponent(file))
            }
        }
    }

    func testRenderTheSignInScreenWithTheDemoButtonAndTheAboutSheet() throws {
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "demo-snap-\(UUID().uuidString)"))
        let s = AppState(tokens: TokenSpy(), defaults: defaults)
        s.setPreviewSignIn(.available)
        // The sign-in screen's own scroll view doesn't render offscreen, so its demo entry is drawn alone, in its card.
        try render("login-demo", DemoEntryButton {}.themeCard(padding: 6 * Theme.unit).padding(16).frame(height: 200))
        s.enterDemo()
        try render("demo-about", DemoAboutSheet().environment(s).frame(height: 360))
    }
}

/// The demo's Pro marks: drawn in the demo only, plain facts, nothing to buy.
@MainActor
final class ProTagTests: XCTestCase {
    func testShownInDemoOnly() {
        XCTAssertTrue(ProTagLogic.shows(isDemo: true))
        XCTAssertFalse(ProTagLogic.shows(isDemo: false))
    }

    func testWordsHaveNoPriceOrBuyControl() {
        for t in [ProTagLogic.label, ProTagLogic.partOfPro, ProTagLogic.history, ProTagLogic.planning] {
            XCTAssertNil(t.range(of: #"\$|subscribe|upgrade|buy|trial"#, options: [.regularExpression, .caseInsensitive]), t)
        }
    }

    func testTagRendersInDemoAndNothingOutside() {
        func width(_ demo: Bool) -> CGFloat {
            let host = UIHostingController(rootView: ProTag().environment(\.isDemo, demo))
            return host.sizeThatFits(in: CGSize(width: 300, height: 100)).width
        }
        XCTAssertGreaterThan(width(true), 10)
        XCTAssertEqual(width(false), 0, accuracy: 0.5)
    }

    func testNoteTakesNoSpaceOutsideDemo() {
        func size(_ demo: Bool) -> CGSize {
            let host = UIHostingController(rootView: ProNote(text: ProTagLogic.history).environment(\.isDemo, demo))
            return host.sizeThatFits(in: CGSize(width: 300, height: 400))
        }
        XCTAssertGreaterThan(size(true).height, 10)
        XCTAssertEqual(size(false).height, 0, accuracy: 0.5)
    }

    func testSectionTagOnlyWhenProAndDemo() {
        func height(pro: Bool, demo: Bool) -> CGFloat {
            let host = UIHostingController(rootView: ThemeSection(title: "Trends", pro: pro) { Text("x") }.environment(\.isDemo, demo).environment(\.dynamicTypeSize, .accessibility3).frame(width: 120))
            return host.sizeThatFits(in: CGSize(width: 120, height: 1000)).height
        }
        // At an accessibility size the tag stacks under the title only when drawn, so the section is taller.
        XCTAssertGreaterThan(height(pro: true, demo: true), height(pro: false, demo: true))
        XCTAssertEqual(height(pro: true, demo: false), height(pro: false, demo: false), accuracy: 0.5)
    }
}
