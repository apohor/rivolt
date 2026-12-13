import Foundation
import Observation

/// The calls behind the first-run setup sheet, kept apart from `APIClient` so a test can see what is sent.
protocol SetupSource: Sendable {
    func homeLocation() async throws -> HomeLocation
    func setHomeLocation(_ body: HomeLocationBody) async throws -> HomeLocation
    func truckPosition(id: String) async throws -> TruckPosition
    func homePlace(latitude: Double, longitude: Double) async throws -> HomePlace
    func statePrice(country: String, state: String) async throws -> StatePrice
    func chargingRates() async throws -> ChargingRates
    func setChargingRates(_ patch: ChargingRatesPatch) async throws -> ChargingRates
}

extension APIClient: SetupSource {}

/// What the setup sheet decides and says, apart from the view.
enum SetupLogic {
    /// Remembered once the person finishes or closes the sheet; it is then never shown again on this phone.
    static let dismissedKey = "rivolt.setup.dismissed"

    /// The sheet is for an account with something left to set: no home yet, or no home rate. Both set means it never shows.
    static func needed(home: HomeLocation, rates: ChargingRates) -> Bool { !home.set || !(rates.homePricePerKwh > 0) }

    /// The state average is offered only for a US home the table knows.
    static func offer(place: HomePlace?, price: StatePrice?) -> StatePrice? {
        guard let place, place.countryCode.uppercased() == "US" else { return nil }
        return price
    }

    /// "$0.33/kWh", with three decimals only when the rate needs them.
    static func rateText(_ rate: Double, currency: String) -> String {
        let needsThree = abs(rate * 100 - (rate * 100).rounded()) > 1e-9
        let f = NumberFormatter()
        f.numberStyle = .currency
        f.currencyCode = currency
        f.locale = Locale(identifier: "en_US")
        f.minimumFractionDigits = needsThree ? 3 : 2
        f.maximumFractionDigits = needsThree ? 3 : 2
        return (f.string(from: NSNumber(value: rate)) ?? String(format: "%.2f %@", rate, currency)) + "/kWh"
    }

    /// "2026 Jan-Aug average, residential (EIA, released 2026-11-24)".
    static func citation(_ p: StatePrice) -> String { "\(p.source.period) average, residential (\(p.source.name), released \(p.source.released))" }
}

/// The first-run setup: home, the electricity price, notifications. Each step is optional; nothing is saved until a button says so.
@MainActor
@Observable
final class SetupModel {
    enum Step: Int, CaseIterable { case home, price, notify }

    private(set) var step = Step.home
    /// nil until the first answers are in; decided once, so saving home inside the sheet does not take the sheet away.
    private(set) var needed: Bool?
    private(set) var home: HomeLocation?
    private(set) var rates: ChargingRates?
    /// The truck's position and what the geocoder calls it, shown before anything is saved.
    private(set) var truck: (lat: Double, lon: Double)?
    private(set) var place: HomePlace?
    private(set) var placeLoading = false
    private(set) var offer: StatePrice?
    private(set) var offerLoaded = false
    private(set) var busy = false
    private(set) var error: String?
    private(set) var finished = false

    @ObservationIgnored private let defaults: UserDefaults
    init(defaults: UserDefaults = .standard) { self.defaults = defaults }

    var dismissed: Bool { defaults.bool(forKey: SetupLogic.dismissedKey) }
    var stepNumber: Int { step.rawValue + 1 }
    var stepCount: Int { Step.allCases.count }
    var currency: String { rates?.homeCurrency.isEmpty == false ? rates!.homeCurrency : "USD" }
    var homeIsSet: Bool { home?.set == true }
    var rateIsSet: Bool { (rates?.homePricePerKwh ?? 0) > 0 }

    /// Reads home and the rate; if something is left to set, the truck's position and its place come next.
    func start(source: some SetupSource, vehicleID: String) async {
        guard needed == nil, !dismissed else { return }
        guard let h = try? await source.homeLocation(), let r = try? await source.chargingRates() else { return }
        home = h
        rates = r
        needed = SetupLogic.needed(home: h, rates: r)
        guard needed == true, !h.set else { return }
        placeLoading = true
        defer { placeLoading = false }
        guard let p = try? await source.truckPosition(id: vehicleID), let c = p.coordinate else { return }
        truck = (c.latitude, c.longitude)
        place = try? await source.homePlace(latitude: c.latitude, longitude: c.longitude)
    }

    func saveHome(source: some SetupSource) async {
        guard let truck, !busy else { return }
        busy = true
        error = nil
        defer { busy = false }
        do {
            // The pin and the place line the person saw: the same point, labelled "Home", from the truck.
            home = try await source.setHomeLocation(HomeLocationBody(set: true, latitude: truck.lat, longitude: truck.lon, label: "Home", address: place?.line, source: "truck"))
            advance()
        } catch {
            self.error = EssentialSettingsWords.failure(error)
        }
    }

    /// On the price step: the state average for the saved home, when it is a US home the table knows.
    func loadOffer(source: some SetupSource) async {
        guard !offerLoaded, let h = home, h.set else { offerLoaded = true; return }
        offerLoaded = true
        var p = place
        let sameAsTruck = truck.map { $0.lat == h.latitude && $0.lon == h.longitude } ?? false
        if p == nil || !sameAsTruck {
            p = try? await source.homePlace(latitude: h.latitude, longitude: h.longitude)
        }
        guard let p, p.countryCode.uppercased() == "US", !p.admin1.isEmpty else { return }
        offer = SetupLogic.offer(place: p, price: try? await source.statePrice(country: p.countryCode, state: p.admin1))
    }

    func useStateAverage(source: some SetupSource) async {
        guard let offer else { return }
        await saveRate(offer.pricePerKwh, state: true, source: source)
    }

    /// The person's own rate; false (with a message) when the text is not a rate.
    func saveOwn(_ text: String, source: some SetupSource) async {
        switch ChargingRatesForm.parse(text) {
        case .failure(let e): error = e.message
        case .success(let v):
            if v <= 0 { error = ChargingRatesForm.RateError.notANumber.message; return }
            await saveRate(v, state: false, source: source)
        }
    }

    private func saveRate(_ rate: Double, state: Bool, source: some SetupSource) async {
        guard !busy else { return }
        busy = true
        error = nil
        defer { busy = false }
        do {
            var patch = ChargingRatesPatch(homePricePerKwh: rate)
            if state { patch.homePriceSource = "state_average" }
            rates = try await source.setChargingRates(patch)
            advance()
        } catch {
            self.error = EssentialSettingsWords.failure(error)
        }
    }

    func advance() {
        error = nil
        if let next = Step(rawValue: step.rawValue + 1) { step = next } else { finish() }
    }

    /// Close or the last step: it is not shown again.
    func finish() {
        defaults.set(true, forKey: SetupLogic.dismissedKey)
        finished = true
    }
}
