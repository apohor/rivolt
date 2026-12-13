import UIKit
import XCTest
@testable import Rivolt

private func chicago() -> Calendar {
    var c = Calendar(identifier: .gregorian)
    c.timeZone = TimeZone(identifier: "America/Chicago")!
    c.locale = Locale(identifier: "en_US")
    return c
}

private func at(_ s: String) -> Date { JSON.parseDate(s)! }

/// A fixture decoded after an edit to its JSON (a field the shared fixture doesn't cover).
private func edited<T: Decodable>(_ type: T.Type, _ name: String, _ edit: (inout [String: Any]) -> Void) throws -> T {
    var obj = try XCTUnwrap(JSONSerialization.jsonObject(with: Fixture.data(name)) as? [String: Any])
    edit(&obj)
    return try JSON.decoder().decode(T.self, from: JSONSerialization.data(withJSONObject: obj))
}

/// One receipt of the shared month with some fields replaced (in the receipt and in each of its sessions).
private func receipt(_ index: Int = 0, _ fields: [String: Any], session: [String: Any] = [:]) throws -> LedgerReceipt {
    let m = try edited(LedgerMonth.self, "ledger_monthly") { o in
        var rs = o["receipts"] as! [[String: Any]]
        var r = rs[index]
        for (k, v) in fields { r[k] = v }
        var ss = r["sessions"] as! [[String: Any]]
        for i in ss.indices { for (k, v) in session { ss[i][k] = v } }
        r["sessions"] = ss
        rs[index] = r
        o["receipts"] = rs
    }
    return try XCTUnwrap(m.receipts?[index])
}

/// A charge whose energy was lost and worked out from the battery's change: Money marks its kWh and cost, and says so under the month's total.
final class MoneyEstimatedEnergyTests: XCTestCase {
    private func estimatedMonth() throws -> LedgerMonth {
        try edited(LedgerMonth.self, "ledger_monthly") { o in
            var energy = o["energy"] as! [String: Any]
            energy["includes_estimated"] = true
            o["energy"] = energy
            var rs = o["receipts"] as! [[String: Any]]
            for i in rs.indices where i == 1 {
                rs[i]["energy_estimated"] = true
                var ss = rs[i]["sessions"] as! [[String: Any]]
                for j in ss.indices { ss[j]["energy_estimated"] = true }
                rs[i]["sessions"] = ss
            }
            o["receipts"] = rs
        }
    }

    func testTheFlagsDecodeAndAreAbsentOnAnOlderServer() throws {
        let m = try estimatedMonth()
        XCTAssertEqual(m.energy.includesEstimated, true)
        XCTAssertEqual(m.receipts?[1].energyEstimated, true)
        XCTAssertEqual(m.receipts?[1].sessions.first?.energyEstimated, true)
        let plain = try Fixture.decode(LedgerMonth.self, "ledger_monthly")
        XCTAssertNil(plain.energy.includesEstimated)
        XCTAssertNil(plain.receipts?[1].energyEstimated)
    }

    func testTheMonthTotalSaysWhenItIncludesAnEstimate() throws {
        let cal = chicago()
        let now = JSON.parseDate("2026-10-12T17:00:00Z")!
        let est = MoneyStatement(month: try estimatedMonth(), months: try Fixture.decode(LedgerSummary.self, "ledger_summary").months, previous: nil, toConfirm: 0, now: now, calendar: cal, metric: false)
        XCTAssertTrue(est.subline.hasPrefix("spent on charging · ~"), est.subline)
        XCTAssertEqual(est.energyNote, MoneyLogic.energyEstimatedTotalNote)
        let plain = MoneyStatement(month: try Fixture.decode(LedgerMonth.self, "ledger_monthly"), months: try Fixture.decode(LedgerSummary.self, "ledger_summary").months, previous: nil, toConfirm: 0, now: now, calendar: cal, metric: false)
        XCTAssertNil(plain.energyNote)
        XCTAssertFalse(plain.subline.contains("~"))
    }

    func testAnEstimatedReceiptsCostIsAnEstimateAndAFreeOneIsNot() throws {
        // Receipt 1 is a home charge with a recorded cost; flagged, its cost reads as an estimate.
        if case .recorded = MoneyReceiptLine(try receipt(1, [:]), currency: "USD").value {} else { return XCTFail("fixture changed: receipt 1 should be a recorded cost") }
        if case .estimated(let s) = MoneyReceiptLine(try receipt(1, ["energy_estimated": true]), currency: "USD").value {
            XCTAssertTrue(s.contains("$"), s)
        } else {
            XCTFail("a recorded cost on an estimated-energy receipt should read as an estimate")
        }
        // Free has no cost to mark.
        if case .free = MoneyReceiptLine(try receipt(1, ["energy_estimated": true, "cost_source": "user", "cost": 0]), currency: "USD").value {} else { XCTFail("free stays free") }
    }

    func testTheShareCardMarksTheEnergyTotalOnlyWhenItIncludesAnEstimate() throws {
        let cal = chicago()
        let est = MoneyShareCard.month(try estimatedMonth(), includeCost: false, offpeakSharePct: nil, calendar: cal, metric: false)
        XCTAssertTrue(est.stats.contains { $0.label == "Energy added" && $0.value.hasPrefix("~") })
        let plain = MoneyShareCard.month(try Fixture.decode(LedgerMonth.self, "ledger_monthly"), includeCost: false, offpeakSharePct: nil, calendar: cal, metric: false)
        XCTAssertFalse(plain.stats.contains { $0.label == "Energy added" && $0.value.hasPrefix("~") })
    }
}

final class MoneyLogicTests: XCTestCase {
    private func month() throws -> LedgerMonth { try Fixture.decode(LedgerMonth.self, "ledger_monthly") }
    private func summary() throws -> LedgerSummary { try Fixture.decode(LedgerSummary.self, "ledger_summary") }

    func testTheSharedFixturesDecode() throws {
        let m = try month()
        XCTAssertEqual(m.period, "2026-09")
        XCTAssertEqual(m.receipts?.count, 4)
        XCTAssertEqual(m.energy.byPlaceKind?.away.dcfc.cost, 23.41)
        let s = try summary()
        XCTAssertEqual(s.months.map(\.period), ["2026-08", "2026-09", "2026-10"])
        XCTAssertEqual(s.toConfirmCount, 0)
        XCTAssertNil(s.months[0].receipts)
        XCTAssertEqual(try Fixture.decode(LedgerSavings.self, "ledger_savings").couldHaveSaved, 15.44)
        XCTAssertEqual(try Fixture.decode(LedgerSavings.self, "ledger_savings_needs").needs, "more_home_sessions")
    }

    func testAPastMonthReadsAsTheWebsStatement() throws {
        let st = MoneyStatement(month: try month(), months: try summary().months, previous: nil, toConfirm: 0, now: at("2026-10-12T17:00:00Z"), calendar: chicago(), metric: false)
        XCTAssertEqual(st.headline, 35.43)
        XCTAssertFalse(st.isCurrentMonth)
        XCTAssertEqual(st.subline, "spent on charging · 180 kWh · 274 mi · $0.129/mi")
        // August spent nothing: no "vs" figure against $0.
        XCTAssertNil(st.delta)
        XCTAssertNil(st.zero)
        XCTAssertNil(st.estimatedPercent)
        XCTAssertEqual(st.issues, [MoneyStatement.Issue(lead: nil, text: "Not included: 1 unpriced session (16.2 kWh)", amber: false)])
        XCTAssertEqual(st.notes, [
            "1 session has no price and isn't in the total.",
            "1 older session's price source was worked out from your home rate rather than recorded.",
        ])
        XCTAssertFalse(st.empty)
        XCTAssertFalse(st.showObservedNotice)
    }

    func testAMonthInProgressIsComparedWithTheSameDaysOfTheLastOne() throws {
        let cur = try edited(LedgerMonth.self, "ledger_monthly") { o in
            o["period"] = "2026-10"
            o["is_current_month"] = true
            o["range"] = ["start": "2026-10-01T05:00:00Z", "end": "2026-11-01T05:00:00Z"]
            o["first_activity_at"] = "2026-10-01T06:00:00Z"
        }
        // September's receipts on the 3rd ($6.81) and 11th ($23.41) are before the 12th; the 17th and 24th are not.
        let st = MoneyStatement(month: cur, months: try summary().months, previous: try month(), toConfirm: nil,
                                now: at("2026-10-12T17:00:00Z"), calendar: chicago(), metric: false)
        XCTAssertTrue(st.isCurrentMonth)
        XCTAssertEqual(try XCTUnwrap(st.delta), (35.43 - 30.22) / 30.22, accuracy: 1e-9)
        XCTAssertEqual(st.deltaLabel, "September 1–12")
        // Without the previous month in full there is nothing to compare with yet.
        let none = MoneyStatement(month: cur, months: try summary().months, previous: nil, toConfirm: nil, now: at("2026-10-12T17:00:00Z"), calendar: chicago(), metric: false)
        XCTAssertNil(none.delta)
    }

    func testAPreviousMonthWithPartOfItsDaysIsNotCompared() throws {
        // September's data starts on the 4th: a past month against it says nothing true.
        let oct = try edited(LedgerMonth.self, "ledger_monthly") { o in o["period"] = "2026-10" }
        let st = MoneyStatement(month: oct, months: try summary().months, previous: nil, toConfirm: nil, now: at("2026-11-12T17:00:00Z"), calendar: chicago(), metric: false)
        XCTAssertNil(st.delta)
        XCTAssertEqual(st.deltaLabel, "September")
    }

    func testTheFirstMonthWithDataIsMarkedPartial() throws {
        let m = try month()
        let months = try summary().months
        let st = MoneyStatement(month: m, months: months, previous: nil, toConfirm: nil, now: .now, calendar: chicago(), metric: false)
        XCTAssertEqual(st.partialFrom, at("2026-09-04T02:00:00Z"))
        XCTAssertEqual(MoneyLogic.shortDay(try XCTUnwrap(st.partialFrom), calendar: chicago()), "Sep 3")
    }

    func testZeroSpendSaysWhyAndPointsAtTheHomeRate() throws {
        let m = try edited(LedgerMonth.self, "ledger_monthly") { o in
            var s = o["spend"] as! [String: Any]
            s["total"] = 0
            s["priced_sessions"] = 0
            s["unpriced_home_rate_estimate"] = NSNull()
            o["spend"] = s
        }
        let st = MoneyStatement(month: m, months: [], previous: nil, toConfirm: nil, now: .now, calendar: chicago(), metric: false)
        XCTAssertEqual(st.zero?.sessions, 1)
        XCTAssertEqual(st.zero?.noRate, true)
        // The "Not included" line is left out: the $0 notice already says it.
        XCTAssertTrue(st.issues.isEmpty)
        // No $/mi on a month with nothing priced.
        XCTAssertEqual(st.subline, "spent on charging · 180 kWh · 274 mi")
    }

    func testBilledAndEstimatedSplitTheHeadline() throws {
        let m = try edited(LedgerMonth.self, "ledger_monthly") { o in
            var s = o["spend"] as! [String: Any]
            s["billed_total"] = 23.41
            s["estimated_total"] = 12.5
            s["estimated_share"] = 0.35
            o["spend"] = s
            o["billed_sessions"] = 1
            o["estimated_sessions"] = 2
        }
        let st = MoneyStatement(month: m, months: [], previous: nil, toConfirm: nil, now: .now, calendar: chicago(), metric: false)
        XCTAssertEqual(st.headline, 23.41 + 12.5, accuracy: 1e-9)
        XCTAssertEqual(st.billed?.billedSessions, 1)
        // The estimated share line is the old wording: not shown next to the billed split.
        XCTAssertNil(st.estimatedPercent)
    }

    func testReceiptLinesSayWhereEachPriceCameFrom() throws {
        let rs = try XCTUnwrap(try month().receipts)
        let away = MoneyReceiptLine(rs[0], currency: "USD")
        XCTAssertEqual(away.value, .dash)
        XCTAssertEqual(away.label, .plain(prefix: false, text: "Price unknown", amber: false))
        XCTAssertEqual(away.action?.label, "Add price →")
        XCTAssertEqual(away.action?.to, .charge("chg-away-1", pricing: false))
        XCTAssertEqual(away.chip.label, "Away")

        let home = MoneyReceiptLine(rs[1], currency: "USD")
        XCTAssertEqual(home.value, .recorded("$5.21"))
        XCTAssertEqual(home.label, .plain(prefix: false, text: "Home rate · $0.13/kWh", amber: false))
        XCTAssertNil(home.action)
        XCTAssertEqual(home.notes, ["2 days"])
        XCTAssertEqual(home.chip.label, "Home")

        let fast = MoneyReceiptLine(rs[2], currency: "USD")
        XCTAssertEqual(fast.value, .recorded("$23.41"))
        XCTAssertEqual(fast.label, .plain(prefix: false, text: "Billed · $0.33/kWh", amber: false))
        XCTAssertEqual(fast.chip.label, "Fast")
    }

    func testEstimatesAndLikelyWrongPricesAreMarked() throws {
        let open = try receipt(2, ["cost_source": "network_estimate", "network": "Electrify America", "network_state": "estimated", "rate": 0.36],
                               session: ["cost_source": "network_estimate", "network_state": "estimated"])
        let o = MoneyReceiptLine(open, currency: "USD")
        XCTAssertEqual(o.value, .estimated("$23.41"))
        XCTAssertEqual(o.label, .plain(prefix: false, text: "Estimated, confirm · Electrify America · $0.36/kWh", amber: false))
        XCTAssertEqual(o.action?.label, "Confirm →")
        XCTAssertEqual(o.action?.to, .charge("chg-fast-1", pricing: true))

        let confirmed = try receipt(2, ["cost_source": "network_estimate", "network": "Electrify America", "network_state": "confirmed"],
                                    session: ["cost_source": "network_estimate", "network_state": "confirmed"])
        XCTAssertEqual(MoneyReceiptLine(confirmed, currency: "USD").value, .recorded("$23.41"))
        XCTAssertTrue(MoneyLogic.sourceLabel(confirmed, currency: "USD").hasPrefix("Confirmed · Electrify America"))

        let observed = try receipt(2, ["cost_source": "observed_estimate", "estimate_month": "2026-10"], session: ["cost_source": "observed_estimate"])
        let ob = MoneyReceiptLine(observed, currency: "USD")
        XCTAssertEqual(ob.value, .estimated("$23.41"))
        XCTAssertEqual(MoneyLogic.sourceLabel(observed, currency: "USD"), "Estimate: typical price seen by DCFC Tracker, Oct 2026 · $0.33/kWh")
        XCTAssertEqual(ob.rateAction, "Set your rate →")
        let undated = try receipt(2, ["cost_source": "observed_estimate", "estimate_month": "2026-13"])
        XCTAssertEqual(MoneyLogic.sourceLabel(undated, currency: "USD"), "Estimate (typical observed price, date unknown) · $0.33/kWh")

        let wrong = try receipt(1, ["place": "away", "flags": ["home_rate_away"]], session: ["flags": ["home_rate_away"]])
        let w = MoneyReceiptLine(wrong, currency: "USD")
        XCTAssertEqual(w.value, .suspect("$5.21"))
        XCTAssertEqual(w.label, .plain(prefix: false, text: "Home rate, but away from home · $0.13/kWh · likely wrong", amber: true))
        XCTAssertEqual(w.action?.label, "Fix price →")
        XCTAssertEqual(w.action?.to, .charge("chg-home-2", pricing: false))

        let pending = try receipt(2, ["cost_source": "home_rate_misapplied", "flags": ["estimate_pending"]], session: ["cost_source": "home_rate_misapplied"])
        let p = MoneyReceiptLine(pending, currency: "USD")
        XCTAssertEqual(p.value, .pending)
        XCTAssertEqual(p.action?.label, "Add price →")

        let free = try receipt(1, ["cost_source": "user", "cost": 0])
        XCTAssertEqual(MoneyReceiptLine(free, currency: "USD").value, .free)
        XCTAssertEqual(MoneyLogic.sourceLabel(free, currency: "USD"), "Free · entered by you")

        let needsRate = try receipt(0, ["needs_rate": true, "rate_slug": "ionna"], session: ["network": "IONNA", "needs_rate": true])
        let n = MoneyReceiptLine(needsRate, currency: "USD")
        XCTAssertEqual(n.rateAction, "Set your rate for IONNA →")
        XCTAssertNil(n.action)
        XCTAssertEqual(MoneyLogic.sourceLabel(needsRate, currency: "USD"), "Needs a price")
    }

    func testARivianReceiptWinsAndSaysSo() throws {
        let billed = try receipt(2, ["billed_cost": 24.10, "billed_currency": "USD", "billed_sessions": 1, "estimated_sessions": 0])
        let b = MoneyReceiptLine(billed, currency: "USD")
        XCTAssertEqual(b.value, .billed("$24.10"))
        XCTAssertEqual(b.label, .billed)

        let estimated = try receipt(1, ["billed_sessions": 0, "estimated_sessions": 1])
        XCTAssertEqual(MoneyReceiptLine(estimated, currency: "USD").label, .plain(prefix: true, text: "Home rate · $0.13/kWh", amber: false))
    }

    func testTheSplitIsOneChargingBarFromTheServersCells() throws {
        let bars = MoneyLogic.splitBars(try month())
        XCTAssertEqual(bars.map(\.label), ["Charging"])
        XCTAssertEqual(bars[0].segments.map(\.label), ["Home", "Away", "Fast"])
        XCTAssertEqual(bars[0].segments.map(\.totals.cost), [12.02, 0, 23.41])
        XCTAssertEqual(bars[0].segments.map(\.totals.sessions), [2, 1, 1])
        // An older server without the cells: its two bars.
        let old = try edited(LedgerMonth.self, "ledger_monthly") { o in
            var e = o["energy"] as! [String: Any]
            e["by_place_kind"] = nil
            o["energy"] = e
        }
        XCTAssertEqual(MoneyLogic.splitBars(old).map(\.label), ["Where", "How"])
    }

    func testFiltersMatchTheWebs() throws {
        let rs = try XCTUnwrap(try month().receipts)
        XCTAssertEqual(rs.filter { MoneyLogic.Filter.home.matches($0) }.map(\.receiptId), ["rcpt_chg-home-2", "rcpt_chg-home-1"])
        XCTAssertEqual(rs.filter { MoneyLogic.Filter.away.matches($0) }.map(\.receiptId), ["rcpt_chg-away-1"])
        XCTAssertEqual(rs.filter { MoneyLogic.Filter.dcfc.matches($0) }.map(\.receiptId), ["rcpt_chg-fast-1"])
        XCTAssertTrue(rs.allSatisfy { !MoneyLogic.Filter.confirm.matches($0) })
        XCTAssertEqual(MoneyLogic.Filter.shown(current: .all, toConfirm: 0), [.all, .home, .away, .dcfc])
        XCTAssertEqual(MoneyLogic.Filter.shown(current: .all, toConfirm: 2), MoneyLogic.Filter.allCases)
    }

    func testDistanceFromHomeIsRoundedSoItNeverGivesAPositionAway() {
        XCTAssertEqual(MoneyLogic.distance(km: 118.19, metric: false), "75 mi")
        XCTAssertEqual(MoneyLogic.distance(km: 118.19, metric: true), "120 km")
        XCTAssertEqual(MoneyLogic.distance(km: 30, metric: false), "19 mi")
        XCTAssertEqual(MoneyLogic.distance(km: 30, metric: true), "30 km")
    }

    /// A flat-rate answer holds only the reason: the card is not shown, and there is no share for the off-peak line.
    func testAFlatRateAnswerHasNoEstimateAndNoShare() throws {
        let flat = try Fixture.decode(LedgerSavings.self, "ledger_savings_flat")
        guard case let .flat(basis) = MoneyLogic.savingsView(flat) else { return XCTFail("expected the flat-rate state") }
        XCTAssertTrue(basis.contains("flat rate"))
        XCTAssertNil(flat.couldHaveSaved)
        XCTAssertNil(flat.offpeakSharePct, "no share, so the share card offers no off-peak line")
        XCTAssertNil(flat.sessionsConsidered)
    }

    /// A flat rate has no off-peak hours and no estimate, so Money draws no Off-peak savings card at all (title and month switch
    /// included); the choice is undone in Settings → Charging → Off-peak schedule.
    func testAFlatRateHidesTheWholeSavingsCard() throws {
        let flat = try Fixture.decode(LedgerSavings.self, "ledger_savings_flat")
        XCTAssertFalse(MoneyLogic.showsSavingsCard(flat, failed: false))
        XCTAssertTrue(MoneyLogic.showsSavingsCard(try Fixture.decode(LedgerSavings.self, "ledger_savings"), failed: false))
        XCTAssertTrue(MoneyLogic.showsSavingsCard(try Fixture.decode(LedgerSavings.self, "ledger_savings_needs"), failed: false), "asking for a schedule still shows")
        XCTAssertTrue(MoneyLogic.showsSavingsCard(nil, failed: false), "still loading")
        XCTAssertFalse(MoneyLogic.showsSavingsCard(nil, failed: true))
    }

    /// The app can't turn it on: its settings write has no such field, so the server's PATCH (which refuses the name) is never sent it.
    func testTheAppsSettingsWriteCannotCarryFlatRate() throws {
        let enc = JSONEncoder()
        enc.keyEncodingStrategy = .convertToSnakeCase
        let all = String(decoding: try enc.encode(ChargingRatesPatch(homePricePerKwh: 0.2, homeCurrency: "USD")), as: UTF8.self)
        XCTAssertFalse(all.contains("flat"), all)
        XCTAssertEqual(Set(Mirror(reflecting: ChargingRatesPatch()).children.compactMap(\.label)), ["homePricePerKwh", "homeCurrency", "gasPricePerGallon", "comparisonMpg", "homePriceSource"])
    }

    func testSavingsReadAsAnEstimate() throws {
        guard case let .saved(saved, moved, leftOut, asCharged, ifMoved, _, considered, basis) = MoneyLogic.savingsView(try Fixture.decode(LedgerSavings.self, "ledger_savings")) else {
            return XCTFail("expected a figure")
        }
        XCTAssertEqual(MoneyLogic.savedHeadline(moved: moved, money: MoneyLogic.money(saved, "USD")),
                       "Moving 8 home charges into your off-peak windows could have saved about $15.44 (estimate).")
        XCTAssertEqual(leftOut, 0)
        XCTAssertEqual(asCharged, 33.47)
        XCTAssertEqual(ifMoved, 18.03)
        XCTAssertEqual(considered, 8)
        XCTAssertFalse(basis.isEmpty)
        XCTAssertEqual(MoneyLogic.savingsView(try Fixture.decode(LedgerSavings.self, "ledger_savings_needs")), .needs(.sessions))
        let schedule = try edited(LedgerSavings.self, "ledger_savings") { $0["needs"] = "offpeak_schedule" }
        XCTAssertEqual(MoneyLogic.savingsView(schedule), .needs(.schedule))
        let left = try edited(LedgerSavings.self, "ledger_savings") { o in
            o["sessions_left_out"] = 3
            o["left_out_reasons"] = ["plugged_in_too_briefly": 2, "some_new_reason": 1]
        }
        guard case let .saved(_, _, n, _, _, reasons, _, _) = MoneyLogic.savingsView(left) else { return XCTFail("expected a figure") }
        XCTAssertEqual(n, 3)
        XCTAssertEqual(reasons, ["plugged in too briefly for the charge to fit in one stretch (2)", "some new reason (1)"])
        XCTAssertEqual(MoneyLogic.leftOutLine(1), "1 session could not be moved and is left out.")
    }

    func testLinksOpenTheWebPages() {
        XCTAssertEqual(MoneyLink.charge("chg/1 x", pricing: true).path, "/charges/chg%2F1%20x#pricing")
        XCTAssertEqual(MoneyLink.homeRate.path, "/settings?tab=charging#cost")
    }

    func testToConfirmChargesComeFromTheChargeList() throws {
        let json = """
        [{"ID":"c1","StartedAt":"2026-10-02T10:00:00Z","Lat":30.2672,"Lon":-97.7431,"PricePerKWh":0.48,"Cost":18.2,"Currency":"USD","network_state":"needs_confirmation",
          "network_evidence":{"candidates":[{"network":"Electrify America"}]}},
         {"ID":"c2","StartedAt":"2026-10-03T10:00:00Z","PricePerKWh":0,"Cost":0,"Currency":"","network_state":"confirmed"}]
        """
        let rows = try JSON.decoder().decode([ConfirmCharge].self, from: Data(json.utf8))
        // The coordinates in the list are dropped while decoding: the type has nothing that could hold a place.
        let fields = Mirror(reflecting: rows[0]).children.compactMap(\.label).map { $0.lowercased() }
        XCTAssertEqual(fields, ["id", "startedat", "priceperkwh", "cost", "currency", "networkstate", "networkevidence"])
        XCTAssertFalse(fields.contains { $0.contains("lat") || $0.contains("lon") || $0.contains("place") || $0.contains("address") })
        let evidence = Mirror(reflecting: try XCTUnwrap(rows[0].networkEvidence?.candidates?.first)).children.compactMap(\.label)
        XCTAssertEqual(evidence, ["network"])
        XCTAssertEqual(rows[0].networkEvidence?.candidates?.first?.network, "Electrify America")
        XCTAssertEqual(rows.filter { MoneyLogic.isOpenNetworkState($0.networkState) }.map(\.id), ["c1"])
    }
}

/// A fake ledger: answers from the fixtures, or fails with the status given.
/// The model reads the month and the summary concurrently, so what the fake's methods touch goes through one lock.
private final class FakeMoney: MoneySource, @unchecked Sendable {
    private let lock = NSLock()
    private var _monthCalls: [(String, String, String?)] = []
    private var _summaryCalls = 0
    private var _fail: Int?
    private var _failMessage = "no"

    var monthCalls: [(String, String, String?)] { lock.withLock { _monthCalls } }
    var summaryCalls: Int { lock.withLock { _summaryCalls } }
    var fail: Int? {
        get { lock.withLock { _fail } }
        set { lock.withLock { _fail = newValue } }
    }
    /// The error text of a failed read (the server's error code for a 402).
    var failMessage: String {
        get { lock.withLock { _failMessage } }
        set { lock.withLock { _failMessage = newValue } }
    }

    func ledgerMonth(month: String, timeZone: String, vehicleID: String?) async throws -> LedgerMonth {
        let (f, msg): (Int?, String) = lock.withLock {
            _monthCalls.append((month, timeZone, vehicleID))
            return (_fail, _failMessage)
        }
        if let f { throw APIError.server(status: f, message: msg) }
        return try edited(LedgerMonth.self, "ledger_monthly") { o in
            o["period"] = month
            o["is_current_month"] = month == "2026-10"
        }
    }

    func ledgerSummary(months: Int, timeZone: String, vehicleID: String?) async throws -> LedgerSummary {
        let f: Int? = lock.withLock {
            _summaryCalls += 1
            return _fail
        }
        if let f { throw APIError.server(status: f, message: "no") }
        return try Fixture.decode(LedgerSummary.self, "ledger_summary")
    }

    func ledgerSavings(month: String) async throws -> LedgerSavings {
        if let fail { throw APIError.server(status: fail, message: "no") }
        return try Fixture.decode(LedgerSavings.self, "ledger_savings")
    }

    func chargesToConfirm() async throws -> [ConfirmCharge] { [] }
    func chargingRate() async throws -> ChargingRate { ChargingRate(homePricePerKwh: 0.13) }
    func ledgerCSV(month: String, timeZone: String, vehicleID: String?) async throws -> Data { Data("record\n".utf8) }
}

@MainActor
final class MoneyModelTests: XCTestCase {
    private let cal = chicago()
    private let now = at("2026-10-12T17:00:00Z")

    func testAMonthOutsideAFreeAccountsWindowIsALimitNotAnError() async throws {
        let src = FakeMoney()
        src.fail = 402
        src.failMessage = "outside_free_window"
        let model = MoneyModel()
        let old = PeriodMonth(containing: at("2026-05-15T17:00:00Z"), calendar: cal)
        await model.load(source: src, vehicleID: nil, period: old, now: now, calendar: cal)
        XCTAssertNil(model.month)
        XCTAssertEqual(model.limit, .outsideFreeWindow)
        XCTAssertNil(model.error, "a limit is not shown as 'Couldn't load this month'")
        // The current month then loads normally, and the limit is gone.
        src.fail = nil
        let cur = PeriodMonth(containing: now, calendar: cal)
        await model.load(source: src, vehicleID: nil, period: cur, now: now, calendar: cal)
        XCTAssertNotNil(model.month)
        XCTAssertNil(model.limit)
    }

    func testAMonthIsReadOnceIn15MinutesAndA429KeepsWhatIsShown() async throws {
        let src = FakeMoney()
        let model = MoneyModel()
        let sep = PeriodMonth(containing: at("2026-09-15T17:00:00Z"), calendar: cal)
        await model.load(source: src, vehicleID: nil, period: sep, now: now, calendar: cal)
        XCTAssertEqual(model.month?.period, "2026-09")
        XCTAssertEqual(src.monthCalls.count, 1)
        XCTAssertEqual(src.monthCalls[0].0, "2026-09")
        XCTAssertEqual(src.monthCalls[0].1, "America/Chicago")
        XCTAssertNil(src.monthCalls[0].2)

        await model.load(source: src, vehicleID: nil, period: sep, now: now.addingTimeInterval(14 * 60), calendar: cal)
        XCTAssertEqual(src.monthCalls.count, 1)
        XCTAssertEqual(src.summaryCalls, 1)

        src.fail = 429
        await model.load(source: src, vehicleID: nil, period: sep, force: true, now: now.addingTimeInterval(20 * 60), calendar: cal)
        XCTAssertEqual(src.monthCalls.count, 2)
        XCTAssertEqual(model.month?.period, "2026-09")
        XCTAssertNotNil(model.summary)
        XCTAssertNil(model.error)

        // Another month never shows September's figures.
        let aug = sep.shifted(by: -1, calendar: cal)
        await model.load(source: src, vehicleID: nil, period: aug, now: now.addingTimeInterval(21 * 60), calendar: cal)
        XCTAssertNil(model.month)
        XCTAssertNotNil(model.error)
        XCTAssertFalse(model.unavailable)
    }

    func testTheTruckIsSentOnlyWhenTheAccountHasMoreThanOne() async {
        let src = FakeMoney()
        let model = MoneyModel()
        await model.load(source: src, vehicleID: "veh-2", period: PeriodMonth(containing: now, calendar: cal), now: now, calendar: cal)
        XCTAssertEqual(src.monthCalls.first?.2, "veh-2")
        // October is in progress: September is read in full for the same-days comparison.
        XCTAssertEqual(src.monthCalls.map(\.0), ["2026-10", "2026-09"])
        XCTAssertEqual(model.previous?.period, "2026-09")
    }

    func testNoLedgerOnTheServerSaysSo() async {
        let src = FakeMoney()
        src.fail = 404
        let model = MoneyModel()
        await model.load(source: src, vehicleID: nil, period: PeriodMonth(containing: now, calendar: cal), now: now, calendar: cal)
        XCTAssertTrue(model.unavailable)
        XCTAssertNil(model.month)
    }

    func testSavingsAreLastMonthByDefaultAndAFailureHidesTheCard() async {
        XCTAssertEqual(MoneyModel.savingsPeriod(.last, now: now, calendar: cal), "2026-09")
        XCTAssertEqual(MoneyModel.savingsPeriod(.now, now: now, calendar: cal), "2026-10")
        let src = FakeMoney()
        let model = MoneyModel()
        await model.loadSavings(source: src, which: .last, now: now, calendar: cal)
        XCTAssertEqual(model.savings?.couldHaveSaved, 15.44)
        src.fail = 429
        await model.loadSavings(source: src, which: .last, force: true, now: now, calendar: cal)
        XCTAssertEqual(model.savings?.couldHaveSaved, 15.44)
        XCTAssertFalse(model.savingsFailed)
        await model.loadSavings(source: src, which: .now, now: now, calendar: cal)
        XCTAssertNil(model.savings)
        XCTAssertTrue(model.savingsFailed)
    }
}

/// Answers the client in place of the server, by path.
private final class MoneyStub: URLProtocol {
    nonisolated(unsafe) static var paths: [String] = []
    nonisolated(unsafe) static var respond: (String) -> (Int, Data) = { _ in (500, Data()) }

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        let path = request.url.map { $0.path + ($0.query.map { "?" + $0 } ?? "") } ?? ""
        Self.paths.append(path)
        let (status, data) = Self.respond(path)
        let resp = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: data)
        client?.urlProtocolDidFinishLoading(self)
    }

    override func stopLoading() {}
}

private struct MoneyNoTokens: TokenStore {
    func token(for server: URL) throws -> String? { nil }
    func setToken(_ token: String, for server: URL) throws {}
    func deleteToken(for server: URL) throws {}
}

final class MoneyClientTests: XCTestCase {
    private func client() -> APIClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [MoneyStub.self]
        return APIClient(baseURL: URL(string: "https://rivolt.example")!, tokens: MoneyNoTokens(), session: URLSession(configuration: config))
    }

    override func setUp() {
        super.setUp()
        MoneyStub.paths = []
    }

    /// The server's own fixture (internal/api decodes it strictly into its type): no coordinates.
    func testToConfirmReadsTheCoordinateFreeList() async throws {
        let body = try Fixture.data("charges_to_confirm")
        MoneyStub.respond = { path in path == "/api/charges/to-confirm" ? (200, body) : (500, Data()) }
        let rows = try await client().chargesToConfirm()
        XCTAssertEqual(MoneyStub.paths, ["/api/charges/to-confirm"])
        XCTAssertEqual(rows.map(\.id), ["chg-confirm-1", "chg-estimated-1", "chg-unpriced-1"])
        XCTAssertEqual(rows[0].networkEvidence?.candidates?.map(\.network), ["Electrify America", "EVgo"])
        XCTAssertEqual(rows[2].pricePerKwh, 0)
        XCTAssertEqual(rows[2].currency, "")
    }

    func testThereIsNoFallbackToTheFullChargeList() async {
        MoneyStub.respond = { _ in (404, Data("404 page not found".utf8)) }
        do {
            _ = try await client().chargesToConfirm()
            XCTFail("expected the 404")
        } catch APIError.server(let status, _, _) {
            XCTAssertEqual(status, 404)
        } catch {
            XCTFail("unexpected \(error)")
        }
        XCTAssertEqual(MoneyStub.paths, ["/api/charges/to-confirm"])
    }

    func testTheCSVIsTheWebsDownload() async throws {
        MoneyStub.respond = { _ in (200, Data("record,month\n".utf8)) }
        let data = try await client().ledgerCSV(month: "2026-09", timeZone: "America/Chicago", vehicleID: nil)
        XCTAssertEqual(String(decoding: data, as: UTF8.self), "record,month\n")
        XCTAssertEqual(MoneyStub.paths, ["/api/ledger/monthly.csv?month=2026-09&tz=America/Chicago"])
    }

    func testARateLimitIsAnError() async {
        MoneyStub.respond = { _ in (429, Data("{\"error\":\"slow down\"}".utf8)) }
        do {
            _ = try await client().chargesToConfirm()
            XCTFail("expected the 429")
        } catch APIError.server(let status, _, _) {
            XCTAssertEqual(status, 429)
        } catch {
            XCTFail("unexpected \(error)")
        }
        XCTAssertEqual(MoneyStub.paths, ["/api/charges/to-confirm"])
    }
}

final class MoneyShareTests: XCTestCase {
    private func month() throws -> LedgerMonth { try Fixture.decode(LedgerMonth.self, "ledger_monthly") }

    func testTheMonthCardAndTheStatementLineFollowTheUnitSetting() throws {
        let km = MoneyShareCard.month(try month(), includeCost: false, offpeakSharePct: nil, calendar: chicago(), metric: true)
        XCTAssertEqual(km.title, "\(Int((try month().driving.miles * 1.609344).rounded()).formatted()) km")
        let d = try month().driving
        XCTAssertEqual(km.stats.last?.value, "\(NumberText.fixed((d.milesWithEnergy ?? 0) * 1.609344 / (d.kwhUsedKnown ?? 1), 2)) km/kWh")
        let withCost = MoneyShareCard.month(try month(), includeCost: true, offpeakSharePct: nil, calendar: chicago(), metric: true)
        let miles = try month().driving.miles
        XCTAssertEqual(withCost.subtitle, "180 kWh · \(NumberText.fixed(miles * 1.609344, 0)) km · $0.080/km")
        let st = MoneyStatement(month: try month(), months: try Fixture.decode(LedgerSummary.self, "ledger_summary").months, previous: nil, toConfirm: 0, now: Date(timeIntervalSince1970: 1_760_288_400), calendar: chicago(), metric: true)
        XCTAssertEqual(st.subline, "spent on charging · 180 kWh · \(NumberText.fixed(miles * 1.609344, 0)) km · $0.080/km")
        for text in [km.title, withCost.subtitle, st.subline] { XCTAssertNil(text.range(of: #"\bmi\b|/mi"#, options: .regularExpression), text) }
    }

    func testTheCardWithoutCostCarriesNoMoney() throws {
        let c = MoneyShareCard.month(try month(), includeCost: false, offpeakSharePct: nil, calendar: chicago(), metric: false)
        XCTAssertEqual(c.eyebrow, "September 2026")
        XCTAssertEqual(c.title, "274 mi")
        XCTAssertEqual(c.subtitle, "3 drives · 4 charges")
        XCTAssertEqual(c.stats, [.init(label: "Driven", value: "274 mi"), .init(label: "Energy added", value: "180 kWh"),
                                 .init(label: "Efficiency", value: "2.46 mi/kWh")])
        XCTAssertEqual(c.notes, [])
        let all = ([c.eyebrow, c.title, c.subtitle] + c.stats.flatMap { [$0.label, $0.value] } + c.notes).joined(separator: " ")
        XCTAssertFalse(all.contains("$"))
    }

    func testCostAndTheOffPeakShareAreOptIn() throws {
        let c = MoneyShareCard.month(try month(), includeCost: true, offpeakSharePct: 72.4, calendar: chicago(), metric: false)
        XCTAssertEqual(c.title, "$35.43")
        XCTAssertEqual(c.subtitle, "180 kWh · 274 mi · $0.129/mi")
        XCTAssertEqual(c.stats, [.init(label: "Home", value: "$12.02"), .init(label: "Away", value: "$0.00"),
                                 .init(label: "Fast charging", value: "$23.41"), .init(label: "Home charging off-peak", value: "72%")])
        XCTAssertEqual(c.notes, ["+ 1 session not yet priced"])
        XCTAssertEqual(MoneyShareCard.fileName(try month()), "rivolt-month-2026-09.png")
        // The model has nothing that could carry a place, an id or a truck.
        XCTAssertEqual(Mirror(reflecting: c).children.compactMap(\.label), ["eyebrow", "title", "subtitle", "stats", "notes", "routeSegments"])
        XCTAssertEqual(c.routeSegments, [], "a month card has no map")
    }

    func testAMonthInProgressSaysSoFar() throws {
        let m = try edited(LedgerMonth.self, "ledger_monthly") { $0["is_current_month"] = true }
        XCTAssertEqual(MoneyShareCard.month(m, includeCost: false, offpeakSharePct: nil, calendar: chicago(), metric: false).eyebrow, "September 2026 so far")
    }

    @MainActor
    func testTheCardIsA1080SquarePNG() throws {
        Theme.registerFonts()
        let card = MoneyShareCard.month(try month(), includeCost: true, offpeakSharePct: 72, calendar: chicago(), metric: false)
        let png = try XCTUnwrap(MoneyShareCardCanvas.png(card))
        let image = try XCTUnwrap(UIImage(data: png))
        XCTAssertEqual(image.size, CGSize(width: 1080, height: 1080))
        let attachment = XCTAttachment(data: png, uniformTypeIdentifier: "public.png")
        attachment.name = "money-share-card.png"
        attachment.lifetime = .keepAlways
        add(attachment)
        if let dir = ProcessInfo.processInfo.environment["SNAPSHOT_DIR"], !dir.isEmpty {
            try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
            try png.write(to: URL(fileURLWithPath: dir).appendingPathComponent("money-share-card.png"))
            let plain = try XCTUnwrap(MoneyShareCardCanvas.png(MoneyShareCard.month(try month(), includeCost: false, offpeakSharePct: nil, calendar: chicago(), metric: false)))
            try plain.write(to: URL(fileURLWithPath: dir).appendingPathComponent("money-share-card-plain.png"))
        }
    }

    func testTheCSVFileIsRemovedWithItsFolder() throws {
        let f = try MoneyExportFile.csv(Data("record,month\n".utf8), month: "2026-09")
        XCTAssertEqual(f.url.lastPathComponent, "rivolt-statement-2026-09.csv")
        XCTAssertEqual(try String(contentsOf: f.url, encoding: .utf8), "record,month\n")
        f.remove()
        XCTAssertFalse(FileManager.default.fileExists(atPath: f.url.deletingLastPathComponent().path))
    }

    func testTheOffPeakShareDecodes() throws {
        let s = try edited(LedgerSavings.self, "ledger_savings") { $0["offpeak_share_pct"] = 64.5 }
        XCTAssertEqual(s.offpeakSharePct, 64.5)
        XCTAssertNil(try Fixture.decode(LedgerSavings.self, "ledger_savings").offpeakSharePct)
    }
}
