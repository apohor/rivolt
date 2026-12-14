import Foundation

/// Authenticated user as returned by `POST /api/auth/login` and
/// `GET /api/auth/me`. `userId` is present on `/me` but not on
/// the login response — optional so one type covers both.
struct AuthUser: Decodable, Equatable {
    let username: String
    let userId: String?
    /// The account's display units, when the server has the setting.
    var units: AccountUnits? = nil
    /// The plan fields of `GET /api/auth/me` (Sprint 14, item 1). Absent only when the server's entitlement lookup failed: show nothing,
    /// gate nothing. Fixtures: me.json (billing off) and me_plan_*.json.
    var plan: String? = nil
    /// What makes it Pro: "stripe" | "apple" | "trial" | "founding" | "grant" | "billing_off" | "demo"; nil on free.
    var planSource: String? = nil
    var planPeriodEnd: Date? = nil
    /// Only while a trial is what grants Pro.
    var planTrialEnds: Date? = nil
    /// A paid subscription set to not renew: Pro stays on until this instant.
    var planCancelsAt: Date? = nil
    /// A failed renewal inside the 7-day grace: Pro stays on until this instant.
    var planGraceEnds: Date? = nil
    /// A lapse: free now, had Pro until this instant, from this source.
    var planEndedAt: Date? = nil
    var planEndedSource: String? = nil
    /// B8: how to show those dates. "utc_date": the `plan_*_date` fields are the UTC calendar dates ("YYYY-MM-DD") of the instants of the same name, shown
    /// as that date in any zone (Stripe's Portal says the same); "instant" (Apple): the device formats the instant; nil on an older server.
    var planDateBasis: String? = nil
    var planPeriodEndDate: String? = nil
    var planTrialEndsDate: String? = nil
    var planCancelsDate: String? = nil
    var planGraceEndsDate: String? = nil
    var planEndedDate: String? = nil
    /// False on a self-hosted or billing-off server: no paywall, price or Manage control.
    var billingEnabled: Bool? = nil
    /// True while a Stripe subscription of this account still grants Pro. The app never offers a purchase then, and tells an Apple payer who is also on Stripe.
    var paidViaStripe: Bool? = nil
    /// The free window's length in days (it changes through the month), nil (unlimited) on Pro.
    var historyDays: Int? = nil
    /// The first day the free window shows, "YYYY-MM-DD" (UTC); nil on Pro.
    var historyFrom: String? = nil
    /// True when all trip planning is Pro for this account (made after the planner cutoff); absent otherwise.
    var plannerProOnly: Bool? = nil
    /// The Pro-only model's phase (docs/PRO_ONLY_MODEL.md): "trial", "grace", "paused", "pro" or "free" (grandfathered). Absent on a server that
    /// does not run the model, and then nothing in the app changes. In "trial", `planTrialEnds` nil means the 30 days have not started yet.
    var planPhase: String? = nil
    /// When the grace after the trial (or the founding year) runs out: recording stops then unless the account subscribes. Only in "grace".
    var planTrialGraceEnds: Date? = nil
    /// True in "paused": the truck is not recorded and the account's own data routes answer 402 until it subscribes. Absent otherwise.
    var recordingPaused: Bool? = nil
    /// The Terms the server wants accepted; absent on a server without the gate.
    var terms: Terms? = nil

    struct Terms: Decodable, Equatable {
        let current: String?
        let accepted: String?
        /// True when the person must accept the current Terms before the server answers data routes.
        let isRequired: Bool

        enum CodingKeys: String, CodingKey { case current, accepted, isRequired = "required" }
    }
}

/// `POST /api/auth/app/token`: the app session token (a bearer token, kept in
/// the Keychain) and who it signs in. Fixture: Fixtures/app_token.json, also
/// checked against the server's type in Go.
struct AppToken: Decodable, Equatable {
    let token: String
    let tokenType: String
    let expiresAt: Date
    let user: AuthUser
}

/// One of Rivian's pictures of a vehicle (`images` on `GET /api/vehicles`): a placement (front, side, three-quarter, rear,
/// side-charging, side-rear, overhead, in-use) and a design (dark or light, to sit on a dark or light page).
struct VehicleImage: Decodable, Equatable {
    let url: String
    var placement: String? = nil
    var design: String? = nil
    var size: String? = nil
}

/// Vehicle metadata returned by `GET /api/vehicles`. We mirror only
/// the fields the home screen needs; the full struct (trim, images,
/// pack_kwh, ...) can be added as views start consuming it.
struct Vehicle: Decodable, Identifiable, Equatable {
    let id: String
    let vin: String
    let name: String
    let model: String
    let modelYear: Int?
    let imageUrl: String?
    /// The software versions, and whether a release-notes link exists for each (the link itself is fetched fresh when
    /// "Release notes" is tapped: Rivian's own expires after an hour).
    let ota: OTA?
    /// On a free account with several vehicles, every vehicle but its primary: listed, recording and alerting, but its history and
    /// detail are Pro (HTTP 402). Absent otherwise.
    var proLocked: Bool? = nil
    /// Rivian's pictures of the vehicle, by placement and design (see VehiclePicture). Absent on a server that doesn't send them.
    var images: [VehicleImage]? = nil
    /// The pack's usable size in kWh as recorded for the vehicle (`pack_kwh`; absent until known): the time left in a charge is worked out from it
    /// when the live state carries none, as the web does.
    var packKwh: Double? = nil

    struct OTA: Decodable, Equatable {
        struct Version: Decodable, Equatable {
            let version: String?
            let hasNotes: Bool?
        }

        let current: Version?
        let available: Version?
    }
}

/// Point-in-time vehicle snapshot from `GET /api/state/{vehicleID}`.
/// Same rule as `Vehicle`: only the fields HomeView reads, more as
/// needed.
///
/// All units match the Go wire format (kilometers, kWh, Celsius).
/// Unit-convert at display time based on user preference — never in
/// the decoder, so debugging against raw responses stays sane.
struct VehicleState: Decodable, Equatable {
    let at: Date?
    let vehicleId: String
    let batteryLevelPct: Double
    let distanceToEmpty: Double   // kilometers
    let gear: String?
    let powerState: String?
    let chargerState: String?
    let chargerPowerKw: Double?
    let chargeTargetPct: Double?
    /// Vehicle speed in km/h; the Now card shows it while driving.
    let speedKph: Double?
    /// The pack size, to work out the time to the charge limit.
    var batteryCapacityKwh: Double?
    /// Tire pressures in bar (0 when a wheel doesn't report) and the software versions: the Truck tab's Vehicle card.
    let tirePressureFlBar: Double?
    let tirePressureFrBar: Double?
    let tirePressureRlBar: Double?
    let tirePressureRrBar: Double?
    let otaCurrentVersion: String?
    let otaAvailableVersion: String?
    /// The live feed's own update words: no longer shown (Now and the Truck tab read the server's `ota.step` on the vehicle).
    let otaStatus: String?
    let otaInstallProgress: Double?
    /// The server's derived update step (`ota_step`, one of ten named keys or `unknown`; absent when idle or on an older server) and the install
    /// percent (`ota_install_percent`, only while installing): read from the monitor, no Rivian call. These, not the raw words above.
    var otaStep: String? = nil
    var otaInstallPercent: Int? = nil
    /// Which closures are shut (`doors_closed`, ...): the Live picture shows the front, rear or side view for an open frunk, liftgate, tonneau
    /// or door, as the web's Live page does. Absent on an older server.
    var doorsClosed: Bool? = nil
    var frunkClosed: Bool? = nil
    var liftgateClosed: Bool? = nil
    var tonneauClosed: Bool? = nil
    /// Rivian's own word for each wheel ("Normal", ...), shown only as theirs and only when it is one of the known low words.
    let tirePressureStatusFl: String?
    let tirePressureStatusFr: String?
    let tirePressureStatusRl: String?
    let tirePressureStatusRr: String?
    /// The Now card's comfort line: the cabin temperature in Celsius (0 when the truck hasn't reported one) and the
    /// truck's own words for preconditioning, pet mode and cabin (climate) hold. Read as given, never worked out.
    let cabinTempC: Double?
    let cabinPreconditioningStatus: String?
    let petModeStatus: String?
    let cabinHoldStatus: String?
    /// The truck's own time left in a charge (minutes; 0 or absent when it sends none) and whether it vouches for it
    /// ("invalid" hides it). The Now card prefers it to our estimate (see ChargeETA).
    let timeToEndMins: Double?
    let chargingTimeEstimationValidity: String?
    /// The truck's last position and drive mode, read only for the Now slot's map and chips (decoded from the state the Now card already
    /// reads; nothing is kept or sent anywhere). Zero is how the truck says "no fix".
    var latitude: Double? = nil
    var longitude: Double? = nil
    var driveMode: String? = nil
    /// The charger's plug status (`chrgr_sts_connected_*` when the cable is in), read by the Live picture rule as the web's panel rule does.
    var chargerStatus: String? = nil

    var coordinate: (lat: Double, lon: Double)? {
        guard let latitude, let longitude, latitude != 0 || longitude != 0 else { return nil }
        return (latitude, longitude)
    }
}

/// `GET /api/vehicles/{id}/now` (now-contract v1): the server's view of the
/// truck's state and freshness, plus the current charge. Null means unknown,
/// never 0. Decoded strictly against the server's own type in
/// internal/api/now_ios_fixture_test.go, through the shared fixture.
struct NowSnapshot: Decodable, Equatable {
    enum Connection: String, Decodable {
        case live, replay, reauth, paused
    }

    enum State: String, Decodable {
        case driving, charging, plugged, parked, asleep, unknown
    }

    struct Charge: Decodable, Equatable {
        let startedAt: Date
        let socStart: Double?
        let peakKw: Double?
        /// The cost so far and where it comes from; absent on servers older than the fields.
        let cost: Double?
        let currency: String?
        let costSource: String?
        let costIsEstimate: Bool?
    }

    /// The drive in progress, from the recorder's open drive row (the server leaves it out once it is older than 15 minutes).
    struct Drive: Decodable, Equatable {
        let startedAt: Date
        let distanceMi: Double
        let durationS: Double
        let energyKwh: Double?
        let efficiencyMiPerKwh: Double?
        let avgSpeedMph: Double?
    }

    struct Ambient: Decodable, Equatable {
        let tempC: Double
        let source: String
        let asOf: Date
        /// clear, partly_cloudy, cloudy, fog, drizzle, rain, snow or thunder; absent on servers older than the field.
        let condition: String?
        let windKph: Double?
    }

    /// Where the truck is, for the demo account only (a public sample point); no real account gets one.
    struct Location: Decodable, Equatable {
        let lat: Double
        let lon: Double
    }

    /// The truck's newest recorded position (own vehicle only; nil when there is none): the map's fix while the live state has none.
    struct LastFix: Decodable, Equatable {
        let lat: Double
        let lon: Double
        let at: Date
    }

    let version: Int
    let at: Date?
    let locationFixAt: Date?
    let connection: Connection
    /// "refused" while Rivian is not giving this account access to the truck; absent otherwise and on servers older than the field.
    /// A string, not an enum: a word this app does not know must not fail the whole read.
    let access: String?
    let state: State
    /// Absent on servers older than the field.
    let asleep: Bool?
    let stateSince: Date?
    let socAtStateStart: Double?
    let tirePressureMinBar: Double?
    let failedSleeps6h: Int
    let vehicleStateFrameAt: Date?
    let charge: Charge?
    /// Only when the user turned outside temperature on.
    let ambient: Ambient?
    /// Present only while driving; absent on servers older than the field.
    let drive: Drive?
    let location: Location?
    let lastFix: LastFix?
    /// Only while asleep: when this sleep began, and the seconds asleep since local midnight (this sleep included).
    let asleepSince: Date?
    let asleepTodayS: Double?

    /// Keys as `.convertFromSnakeCase` produces them. It capitalizes each
    /// segment with `String.capitalized`, which turns "6h" into "6H", so
    /// `failed_sleeps_6h` arrives as `failedSleeps6H`, not `failedSleeps6h`.
    private enum CodingKeys: String, CodingKey {
        case version, at, locationFixAt, connection, access, state, asleep, stateSince
        case socAtStateStart, tirePressureMinBar
        case failedSleeps6h = "failedSleeps6H"
        case vehicleStateFrameAt, charge, ambient, drive, location, lastFix, asleepSince, asleepTodayS
    }
}
