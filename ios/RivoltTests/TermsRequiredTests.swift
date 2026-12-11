import SwiftUI
import XCTest
@testable import Rivolt

private final class TermsStub: URLProtocol {
    nonisolated(unsafe) static var status = 200
    nonisolated(unsafe) static var body = #"{"username":"sam","terms":{"current":"2","accepted":null,"required":true}}"#
    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    /// Every request seen, as "METHOD path body".
    nonisolated(unsafe) static var seen: [String] = []
    nonisolated(unsafe) static var acceptStatus: Int?
    override func startLoading() {
        var body = ""
        if let stream = request.httpBodyStream {
            stream.open()
            var buf = [UInt8](repeating: 0, count: 4096)
            let n = stream.read(&buf, maxLength: buf.count)
            if n > 0 { body = String(decoding: buf[0..<n], as: UTF8.self) }
            stream.close()
        } else if let d = request.httpBody { body = String(decoding: d, as: UTF8.self) }
        Self.seen.append("\(request.httpMethod ?? "") \(request.url!.path) \(body)")
        let isAccept = request.url!.path == "/api/terms/accept"
        let status = isAccept ? (Self.acceptStatus ?? Self.status) : Self.status
        let resp = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(Self.body.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}

private final class TermsToken: TokenStore, @unchecked Sendable {
    func token(for server: URL) throws -> String? { "tok" }
    func setToken(_ token: String, for server: URL) throws {}
    func deleteToken(for server: URL) throws {}
}

@MainActor
final class TermsRequiredTests: XCTestCase {
    private func state() async throws -> AppState {
        let c = URLSessionConfiguration.ephemeral
        c.protocolClasses = [TermsStub.self]
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "terms-tests-\(UUID().uuidString)"))
        TermsStub.status = 200
        TermsStub.acceptStatus = nil
        TermsStub.seen = []
        TermsStub.body = #"{"username":"sam"}"#
        let s = AppState(tokens: TermsToken(), defaults: defaults, session: URLSession(configuration: c))
        await s.bootstrap()
        return s
    }

    func testMeCarriesTheTermsAndAnOldServerCarriesNone() throws {
        let me = try JSON.decoder().decode(AuthUser.self, from: Data(#"{"username":"sam","terms":{"current":"2","accepted":null,"accepted_at":null,"required":true}}"#.utf8))
        XCTAssertEqual(me.terms?.isRequired, true)
        XCTAssertNil(try JSON.decoder().decode(AuthUser.self, from: Data(#"{"username":"sam"}"#.utf8)).terms)
    }

    func testTheGateFollowsMe() async throws {
        let s = try await state()
        XCTAssertFalse(s.termsRequired)
        TermsStub.body = #"{"username":"sam","terms":{"current":"2","accepted":null,"required":true}}"#
        await s.recheckTerms()
        XCTAssertTrue(s.termsRequired)
        TermsStub.body = #"{"username":"sam","terms":{"current":"2","accepted":"2","required":false}}"#
        await s.recheckTerms()
        XCTAssertFalse(s.termsRequired, "after accepting on the web, the check lets the app through")
    }

    func testAnUnreachableServerLeavesTheAnswerAsItWas() async throws {
        let s = try await state()
        TermsStub.body = #"{"username":"sam","terms":{"current":"2","accepted":null,"required":true}}"#
        await s.recheckTerms()
        TermsStub.status = 503
        await s.recheckTerms()
        XCTAssertTrue(s.termsRequired)
    }

    func testADataRouteRefusalRaisesTheGateEvenMidSession() async throws {
        let s = try await state()
        TermsStub.status = 403
        TermsStub.body = #"{"error":"terms_required","current":"2"}"#
        do { _ = try await s.client.vehicles(); XCTFail("403 should throw") } catch APIError.server(let status, let message, _) {
            XCTAssertEqual(status, 403)
            XCTAssertEqual(message, "terms_required")
        }
        try await Task.sleep(nanoseconds: 100_000_000)
        XCTAssertTrue(s.termsRequired)
    }

    func testTheWordsReplaceTheDeadEnd() {
        let err = APIError.server(status: 403, message: "terms_required")
        XCTAssertEqual(UserFacingError.words(err), "Accept the updated Terms to continue.")
        XCTAssertEqual(UserFacingError.words(APIError.server(status: 403, message: "nope")), "This server doesn't allow that from the app.")
        XCTAssertEqual(ChargingRatesModel.saveError(err), .termsRequired)
        let words = [TermsUpdated.newTitle, TermsUpdated.updatedTitle, TermsUpdated.newExplanation, TermsUpdated.updatedExplanation,
                     TermsUpdated.agree, TermsUpdated.saveFailed, TermsUpdated.webFallback].joined(separator: " ")
        for banned in ["OK", "Normal", "safe", "secure", "towing", "metered", "exact", "measured", "nofficial"] {
            XCTAssertFalse(words.contains(banned), banned)
        }
    }

    /// The app accepts in place (no trip to the web): the call is the web's own, POST /api/terms/accept with the version shown,
    /// and the gate opens on the server's answer.
    func testAcceptingInTheAppRecordsTheShownVersionAndOpensTheGate() async throws {
        let s = try await state()
        TermsStub.body = #"{"username":"sam","terms":{"current":"2026-10-23","accepted":null,"required":true}}"#
        await s.recheckTerms()
        XCTAssertTrue(s.termsRequired)
        XCTAssertEqual(s.termsVersion, "2026-10-23")
        XCTAssertNil(s.termsAcceptedBefore, "a new account: One more step")
        TermsStub.seen = []
        TermsStub.body = #"{"ok":true,"username":"sam","terms":{"current":"2026-10-23","accepted":"2026-10-23","required":false}}"#
        try await s.acceptTerms()
        XCTAssertFalse(s.termsRequired)
        let accept = try XCTUnwrap(TermsStub.seen.first { $0.hasPrefix("POST /api/terms/accept") })
        XCTAssertTrue(accept.contains(#""version":"2026-10-23""#), accept)
    }

    /// The gate raised by a data route's 403 before `me` said which version: Continue asks `me` first and sends that version (never nothing).
    func testAcceptAfterADataRoute403SendsTheVersionFromMe() async throws {
        let s = try await state()
        TermsStub.status = 403
        TermsStub.body = #"{"error":"terms_required","current":"2026-10-23"}"#
        _ = try? await s.client.vehicles()
        try await Task.sleep(nanoseconds: 100_000_000)
        XCTAssertTrue(s.termsRequired)
        TermsStub.status = 200
        TermsStub.acceptStatus = 200
        TermsStub.body = #"{"username":"sam","terms":{"current":"2026-10-23","accepted":null,"required":true}}"#
        TermsStub.seen = []
        try await s.acceptTerms()
        let accept = try XCTUnwrap(TermsStub.seen.first { $0.hasPrefix("POST /api/terms/accept") }, "Continue must send the accept")
        XCTAssertTrue(accept.contains(#""version":"2026-10-23""#), accept)
    }

    /// The version moved on while the screen was open: 409 is no error, the screen shows the new version and asks again.
    func testAStaleVersionRereadsAndAsksAgain() async throws {
        let s = try await state()
        TermsStub.body = #"{"username":"sam","terms":{"current":"1","accepted":"0","required":true}}"#
        await s.recheckTerms()
        XCTAssertEqual(s.termsAcceptedBefore, "0", "an account that accepted before: We updated our terms")
        TermsStub.acceptStatus = 409
        TermsStub.body = #"{"username":"sam","error":"version_not_current","terms":{"current":"2","accepted":"0","required":true}}"#
        try await s.acceptTerms()
        XCTAssertTrue(s.termsRequired)
        XCTAssertEqual(s.termsVersion, "2")
    }

    /// A refusal (an older server that does not take the app's acceptance, or no signal) is thrown for the screen to say, and
    /// the gate stays.
    func testARefusalIsThrownAndTheGateStays() async throws {
        let s = try await state()
        TermsStub.body = #"{"username":"sam","terms":{"current":"2","accepted":null,"required":true}}"#
        await s.recheckTerms()
        TermsStub.acceptStatus = 403
        TermsStub.body = #"{"error":"app_write_denied"}"#
        do { try await s.acceptTerms(); XCTFail("403 should throw") } catch {}
        XCTAssertTrue(s.termsRequired)
    }

    func testTheWordsFollowTheWebAndTheAccount() {
        XCTAssertEqual(TermsUpdated.title(acceptedBefore: nil), "One more step")
        XCTAssertEqual(TermsUpdated.title(acceptedBefore: "2026-10-17"), "We updated our terms")
        XCTAssertEqual(TermsUpdated.agree, "I agree to the Terms of Service and Privacy Policy")
        XCTAssertEqual(TermsUpdated.termsURL(URL(string: "https://rivolt.dev")!).absoluteString, "https://rivolt.dev/terms")
        XCTAssertEqual(TermsUpdated.privacyURL(URL(string: "https://rivolt.dev")!).absoluteString, "https://rivolt.dev/privacy")
    }

    func testRenderTheTermsScreen() throws {
        Theme.registerFonts()
        for (scheme, before, agreed, failed) in [(ColorScheme.light, String?.none, false, false), (.dark, nil, true, false), (.light, "2026-10-17", false, true), (.dark, "2026-10-17", true, true)] {
            let view = TermsUpdatedContent(server: URL(string: "https://rivolt.dev/")!, version: "2026-10-23", acceptedBefore: before,
                                           agreed: .constant(agreed), failed: failed, onRead: { _ in }, onContinue: {})
                .frame(width: 393).background(Theme.background).environment(\.colorScheme, scheme)
            let r = ImageRenderer(content: view)
            r.scale = 2
            let image = try XCTUnwrap(r.uiImage, "terms did not render")
            XCTAssertGreaterThan(image.size.height, 100)
            let png = try XCTUnwrap(image.pngData())
            let file = "terms-\(before == nil ? "new" : "updated")-\(agreed ? "ticked" : "unticked")-\(scheme == .dark ? "dark" : "light").png"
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
}

final class TermsUpdatedExtrasTests: XCTestCase {
    func testTheScreenNamesTheVersionAndKeepsExportAndDeleteOnTheWeb() {
        XCTAssertEqual(TermsUpdated.updatedOn("2026-10-23"), "Terms updated 2026-10-23")
        XCTAssertNil(TermsUpdated.updatedOn(nil))
        XCTAssertNil(TermsUpdated.updatedOn(""))
        XCTAssertEqual(TermsUpdated.dataURL(URL(string: "https://rivolt.dev")!).absoluteString, "https://rivolt.dev/settings?tab=data")
        XCTAssertEqual(TermsUpdated.dataLine, "Export or delete your data")
    }
}
