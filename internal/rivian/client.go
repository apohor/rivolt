// Package rivian is Rivolt's adapter to the undocumented Rivian owner-app
// GraphQL API. The public surface is intentionally narrow so we can swap
// the implementation if the upstream breaks.
//
// NOTE: this is a stub. Credentials flow, token refresh, and the real
// GraphQL calls are implemented in follow-up commits once we vendor or
// reimplement a community Rivian client in Go.
package rivian

import (
	"context"
	"errors"
	"time"
)

// Credentials is what the operator submits via Settings → Rivian account.
// Stored encrypted at rest; never logged.
type Credentials struct {
	Email    string
	Password string
	OTP      string // optional: populated only for the initial MFA challenge
}

// Vehicle is a minimum-useful projection of a Rivian vehicle. More
// fields will be added as we flesh out the client.
type Vehicle struct {
	ID string `json:"id"`
	// ProLocked marks, on a free account with several vehicles, every vehicle but its primary: listed, recorded and alerting, but its history
	// and detail are Pro. Set by the API, never by Rivian.
	ProLocked bool   `json:"pro_locked,omitempty"`
	VIN       string `json:"vin"`
	Name      string `json:"name"`
	Model     string `json:"model"` // "R1T" | "R1S"
	ModelYear int    `json:"model_year,omitempty"`
	Make      string `json:"make,omitempty"`
	TrimID    string `json:"trim_id,omitempty"`   // e.g. "PKG-ADV", "LRG-DM-PRFM"
	TrimName  string `json:"trim_name,omitempty"` // e.g. "Adventure Package"
	// PackKWh is the usable battery capacity inferred from model /
	// trim. Used by the live recorder to estimate energy from SoC
	// deltas when Rivian's live session feed doesn't report power.
	PackKWh float64 `json:"pack_kwh,omitempty"`
	// ImageURL is a pre-rendered 3/4 view of the configured vehicle,
	// populated lazily via GetVehicleImages. Empty string when not
	// yet fetched or when the Rivian image service didn't return one.
	// This is a convenience pick (hero image) — the full set of
	// rendered angles (front, rear, side, interior, etc.) is in
	// Images.
	ImageURL string `json:"image_url,omitempty"`
	// Images is the full set of configurator-rendered images Rivian
	// returns for this vehicle — typically 6-8 angles including
	// 3/4 front, side profile, rear, interior cabin, wheel detail,
	// etc. Each entry carries a `placement` tag describing the
	// camera angle so the UI can build a gallery or swap the hero
	// image on hover.
	Images []VehicleImage `json:"images,omitempty"`
	// OTA is the current and available software release with release-notes
	// links (stored by the OTA sync, served by /api/vehicles); nil until the
	// first fetch.
	OTA *OTAInfo `json:"ota,omitempty"`
	// FieldSupport says which live fields to trust on this model: reported,
	// estimate, best_effort or unavailable (see FieldSupport).
	FieldSupport map[string]string `json:"field_support,omitempty"`
	// InfoSynced is set by RefreshVehicleInfo when the image service answered, so StoredInfo marks the stored copy as complete. Never on the wire.
	InfoSynced bool `json:"-"`
}

// State is a point-in-time snapshot of one vehicle. Units are metric at
// the wire; the UI converts for display based on user preference.
type State struct {
	// At is wall-clock time when this snapshot was assembled by the
	// recorder (REST or WS receive time). Always monotonic with the
	// process clock. Use LocationFixAt for the actual GPS-fix age.
	// Earlier code sourced this from GNSSLocation.TimeStamp which
	// could be hours stale (parking garage, sleeping car) and caused
	// drive/charge sessions to fragment because lifecycle gap checks
	// saw spurious 38h "gaps".
	At time.Time `json:"at"`
	// LocationFixAt is the timestamp Rivian reports on the GNSS
	// location field — i.e. when the GPS receiver last had a lock.
	// Zero when not present in the payload. May lag At by hours
	// when the car is parked indoors.
	LocationFixAt   time.Time `json:"location_fix_at,omitempty"`
	VehicleID       string    `json:"vehicle_id"`
	BatteryLevelPct float64   `json:"battery_level_pct"` // 0..100
	// BatteryCapacityKWh is the vehicle's self-reported usable pack
	// capacity in kWh (batteryCapacity field on vehicleState). Zero
	// when the field wasn't included in the subscription push or
	// when an older firmware doesn't emit it.
	BatteryCapacityKWh float64 `json:"battery_capacity_kwh"`
	DistanceToEmpty    float64 `json:"distance_to_empty"` // kilometers
	OdometerKm         float64 `json:"odometer_km"`
	Gear               string  `json:"gear"`          // "P" | "R" | "N" | "D"
	DriveMode          string  `json:"drive_mode"`    // "everyday" | "sport" | ...
	ChargerState       string  `json:"charger_state"` // "charging_active" | "charger_disconnected" | ...
	ChargerPowerKW     float64 `json:"charger_power_kw"`
	ChargeTargetPct    float64 `json:"charge_target_pct"` // 0..100
	// ChargerStatus is the physical plug state ("chrgr_sts_connected_charging",
	// "chrgr_sts_not_connected", ...) — different from ChargerState which is
	// the session state.
	ChargerStatus           string  `json:"charger_status"`
	ChargePortState         string  `json:"charge_port_state"` // "open" | "closed" | ""
	RemoteChargingAvailable string  `json:"remote_charging_available"`
	Latitude                float64 `json:"latitude"`
	Longitude               float64 `json:"longitude"`
	SpeedKph                float64 `json:"speed_kph"`
	HeadingDeg              float64 `json:"heading_deg"`
	AltitudeM               float64 `json:"altitude_m"`
	// Aggregate closures / locks.
	Locked         bool `json:"locked"` // all LOCK_STATE_ENTITIES not unlocked
	DoorsClosed    bool `json:"doors_closed"`
	FrunkClosed    bool `json:"frunk_closed"`
	LiftgateClosed bool `json:"liftgate_closed"`
	TailgateClosed bool `json:"tailgate_closed"`
	TonneauClosed  bool `json:"tonneau_closed"`
	// Climate / power.
	CabinTempC                 float64 `json:"cabin_temp_c"`
	OutsideTempC               float64 `json:"outside_temp_c"`
	CabinPreconditioningStatus string  `json:"cabin_preconditioning_status"`
	// PowerState is the vehicle's high-level power mode reported by the
	// gateway: "sleep" | "standby" | "ready" | "go" | "vehicle_reset" |
	// "ota_update" | "shutdown" | "" (unknown). Mirrors home-assistant-rivian's powerState sensor.
	PowerState string `json:"power_state"`
	// ReplaySession is what Rivian's live charging session would report
	// alongside this frame (the running billed price at a Rivian
	// Adventure Network stop), carried only by replayed frames (the
	// sample corpus). The replay source applies it as a live session
	// after recording the frame; it never reaches the cache or JSON.
	ReplaySession *LiveSession `json:"-"`
	// PowerStateAt is when the car reported PowerState (Rivian's
	// powerState.timeStamp, or the Parallax power.state frame time);
	// zero when unknown. Anchors wake attribution (actions.go).
	PowerStateAt time.Time `json:"-"`
	// ChargingSchedules are the vehicle's scheduled charging windows
	// (charging_schedule.go), read on connect, daily and at plug-in; nil
	// until the first read. They explain a car that is plugged in and not
	// charging.
	ChargingSchedules []ChargingSchedule `json:"charging_schedules,omitempty"`
	// ChargingSchedulesUnavailable is true when Rivian refuses to share this
	// vehicle's schedules with the account (shared or authorized-driver
	// accounts get FORBIDDEN). Not an error: the Now line just has nothing
	// to say. Re-read after a week.
	ChargingSchedulesUnavailable bool `json:"charging_schedules_unavailable,omitempty"`
	// ChargerStatusPx marks a ChargerStatus taken from Parallax
	// charging.session.status, on a vehicle whose vehicleState sends none
	// (an R2). The recorder trusts it for "plugged" but keeps its power
	// inference as the fallback.
	ChargerStatusPx bool `json:"-"`
	// VehicleStateFrameAt rides only on the snapshot the lease owner
	// publishes for peer pods (liveStatePublisher), so they can serve
	// /now's vehicle_state_frame_at; never set on the cache.
	VehicleStateFrameAt *time.Time `json:"vehicle_state_frame_at,omitempty"`
	// Safety / maintenance.
	AlarmSoundStatus        string `json:"alarm_sound_status"`
	TwelveVoltBatteryHealth string `json:"twelve_volt_battery_health"`
	WiperFluidState         string `json:"wiper_fluid_state"`
	// Software (OTA). Available version may equal current when nothing is
	// pending. Install progress is 0..100.
	OtaCurrentVersion   string  `json:"ota_current_version"`
	OtaAvailableVersion string  `json:"ota_available_version"`
	OtaStatus           string  `json:"ota_status"`
	OtaInstallProgress  float64 `json:"ota_install_progress"`
	// OtaStep and OtaInstallPercent are derived when GET /api/state serves the state (WithOTADerived), never stored or published: the step
	// of the update as one of OTASteps' keys (absent when idle, "unknown" for a word we have not seen), and the install's whole percent
	// only while the step is "installing". The same rules as ota.step and ota.install_progress on /api/vehicles; clients read these two
	// instead of the raw ota_status and ota_install_progress above, which stay as the truck sent them.
	OtaStep           string `json:"ota_step,omitempty"`
	OtaInstallPercent *int   `json:"ota_install_percent,omitempty"`
	// Tires. Pressures reported in bar (per home-assistant-rivian's
	// native unit declaration). Status is a string like "Normal" /
	// "Warning_Soft" / "" (unknown); see tire_status.go for the words that count.
	TirePressureFLBar    float64 `json:"tire_pressure_fl_bar"`
	TirePressureFRBar    float64 `json:"tire_pressure_fr_bar"`
	TirePressureRLBar    float64 `json:"tire_pressure_rl_bar"`
	TirePressureRRBar    float64 `json:"tire_pressure_rr_bar"`
	TirePressureStatusFL string  `json:"tire_pressure_status_fl"`
	TirePressureStatusFR string  `json:"tire_pressure_status_fr"`
	TirePressureStatusRL string  `json:"tire_pressure_status_rl"`
	TirePressureStatusRR string  `json:"tire_pressure_status_rr"`
	// High-voltage battery pack cell temperatures (°C). Not in the
	// legacy vehicleState selection — merged in from the Parallax
	// energy.high_voltage.battery_state topic (see parallax.go). Zero
	// means "not yet reported" (the topic only streams while awake).
	PackTempAvgC float64 `json:"pack_temp_avg_c"`
	PackTempMaxC float64 `json:"pack_temp_max_c"`
	PackTempMinC float64 `json:"pack_temp_min_c"`
	// Charging context populated during an active session. Zero/empty
	// outside a session — clients gate UI on ChargerState first.
	//   TimeToEndMins:               minutes to a full charge at the
	//     current rate (0 when not charging or undefined).
	//   TripTargetSoCPct:            Rivian's recommended target SoC
	//     for the active trip plan, 0..100.
	//   TripTargetMinsRemaining:     minutes until the trip target
	//     SoC is hit at the current rate.
	//   ChargerDerateStatus:         "active" / "inactive" / "" — set
	//     when Rivian flags the station as derated below nameplate.
	//   ChargingDisabledAll:         "true" / "false" / "" — when
	//     "true", the car refuses to charge regardless of cable state.
	//   ChargingTimeEstimationValidity: "valid" / "invalid" / "" —
	//     SPA hides the time estimate when invalid.
	TimeToEndMins float64 `json:"time_to_end_mins"`
	// TimeToEndSource is "estimate" when TimeToEndMins came from Parallax
	// charging.session.time_estimation (an R2's vehicleState reports none),
	// "" when the vehicle's own vehicleState gave it.
	TimeToEndSource                string  `json:"time_to_end_source,omitempty"`
	TripTargetSoCPct               float64 `json:"trip_target_soc_pct"`
	TripTargetMinsRemaining        float64 `json:"trip_target_mins_remaining"`
	ChargerDerateStatus            string  `json:"charger_derate_status"`
	ChargingDisabledAll            string  `json:"charging_disabled_all"`
	ChargingTimeEstimationValidity string  `json:"charging_time_estimation_validity"`
	// TrailerState is whether a trailer is connected, from Parallax body.trailer.state: "present", "not_present" or ""
	// (unknown). The connector, not the load (see trailer.go).
	TrailerState string `json:"trailer_state,omitempty"`
	// Driver identity + special modes. Empty when the field hasn't
	// been emitted by the subscription yet (e.g. brand-new tab) or
	// when the mode isn't active.
	ActiveDriverName         string `json:"active_driver_name"`
	GearGuardLocked          string `json:"gear_guard_locked"`
	PetModeStatus            string `json:"pet_mode_status"`
	PetModeTemperatureStatus string `json:"pet_mode_temperature_status"`
	CabinHoldStatus          string `json:"cabin_hold_status"`
	// Window-closed states. Surfaced as raw Rivian enum strings
	// instead of bool because the closure vocabulary for windows
	// is much richer than doors ("opened", "open_allowed",
	// "obstructed_while_opening_close_allowed", "closed", …). The
	// SPA title-cases the value so the user sees the truth without
	// us guessing at a closed/open derivation.
	WindowFrontLeftClosed  string `json:"window_front_left_closed"`
	WindowFrontRightClosed string `json:"window_front_right_closed"`
	WindowRearLeftClosed   string `json:"window_rear_left_closed"`
	WindowRearRightClosed  string `json:"window_rear_right_closed"`

	// motion is set only on the recorder's lifecycle view (motionView): the gear is a driving gear because the truck is moving in
	// power state go while its gear reads park or nothing, not because the truck reported one. motionStartOdoKm is the odometer of the
	// frame before the motion was seen (0 when unknown), so a drive opened by motion starts where the truck stood.
	motion      bool
	motionMoved bool // this frame moved (an odometer rise or a new fix at speed)
	// ownFix: this frame carries a GPS fix together with the speed measured with it (ownFixKph): a Parallax gnss frame, or a
	// vehicleState push with a fix. The cached SpeedKph is not that: a push's speed 0 is dropped by mergeState, so the last moving speed
	// would ride on a stopped truck's fresh fix.
	ownFix           bool
	ownFixKph        float64
	motionStartOdoKm float64
}

// LiveSession is the snapshot of an in-progress charging session,
// pulled from Rivian's `chrg/user/graphql` endpoint via
// getLiveSessionData. All zero/empty when no session is active.
// Units: power in kW, energy in kWh, rate in km/h, SoC in percent,
// time fields in whole seconds.
type LiveSession struct {
	At                       time.Time `json:"at"`
	VehicleID                string    `json:"vehicle_id"`
	Active                   bool      `json:"active"`
	VehicleChargerState      string    `json:"vehicle_charger_state"`
	StartTime                string    `json:"start_time"`
	TimeElapsedSeconds       int64     `json:"time_elapsed_seconds"`
	TimeRemainingSeconds     int64     `json:"time_remaining_seconds"`
	PowerKW                  float64   `json:"power_kw"`
	KilometersChargedPerHour float64   `json:"kilometers_charged_per_hour"`
	RangeAddedKm             float64   `json:"range_added_km"`
	TotalChargedEnergyKWh    float64   `json:"total_charged_energy_kwh"`
	// PackKWh / ThermalKWh / OutletsKWh / SystemKWh come only from the
	// Parallax ChargingSessionLiveData breakdown. The regular
	// ChargingSession subscription leaves them at zero. Together they
	// approximate where the wall energy went: into the pack, into
	// thermal management, into 12V outlets / accessories, and into
	// other vehicle systems. ThermalKWh is the closest thing Rivian
	// gives us to a "battery temperature" signal — high values during
	// a session mean the BMS is working hard to heat or cool the pack.
	PackKWh         float64 `json:"pack_kwh"`
	ThermalKWh      float64 `json:"thermal_kwh"`
	OutletsKWh      float64 `json:"outlets_kwh"`
	SystemKWh       float64 `json:"system_kwh"`
	SoCPct          float64 `json:"soc_pct"`
	CurrentPrice    string  `json:"current_price"`
	CurrentCurrency string  `json:"current_currency"`
	IsFreeSession   bool    `json:"is_free_session"`
	IsRivianCharger bool    `json:"is_rivian_charger"`
	// RivianChargerKnown is true when a source reported isRivianCharger
	// (only the REST getLiveSessionHistory fetch does), so a false
	// IsRivianCharger means "another network", not "not reported".
	RivianChargerKnown bool `json:"rivian_charger_known,omitempty"`
	// Network is the display name of the charging network billing the
	// session (e.g. "Rivian Adventure Network") when a source knows it.
	// Rivian's live-session APIs carry no network name, so today only
	// the sample corpus sets it; empty means unknown.
	Network string `json:"network,omitempty"`
	// parallax marks a push from the Parallax charge breakdown, whose protobuf frame always carries every count, so its
	// zeros are real (a new session that has counted nothing yet) rather than "not reported".
	parallax bool
	// pxElapsed is the elapsed time the last Parallax push reported (pxElapsedKnown once one has), carried through the merge
	// so a later Parallax push can tell a new session from this one without reading the other stream's clock.
	pxElapsed      int64
	pxElapsedKnown bool
}

// Client is the high-level API surface Rivolt uses against Rivian.
// Concrete implementations live in live.go (real upstream) and
// mock.go (offline fixture for tests and demos).
type Client interface {
	Login(ctx context.Context, creds Credentials) error
	Vehicles(ctx context.Context) ([]Vehicle, error)
	State(ctx context.Context, vehicleID string) (*State, error)
}

// ErrNotImplemented is returned by the stub. Every method that hits the
// network returns this until we land the real client. Callers should
// treat ErrNotImplemented as "fine for boot, unusable at runtime."
var ErrNotImplemented = errors.New("rivian: client not implemented yet")

// ErrNotAuthenticated means the caller invoked a data method before
// Login succeeded (or after the session was cleared).
var ErrNotAuthenticated = errors.New("rivian: not authenticated; call Login first")

// ErrVehicleNotFound means the caller asked for state on a vehicle ID
// the client does not know about.
var ErrVehicleNotFound = errors.New("rivian: vehicle not found")

// StubClient is a safe-to-boot placeholder so cmd/rivolt compiles and
// the HTTP server comes up even before the real client is wired.
type StubClient struct{}

// NewStub returns a StubClient. Use this in main.go until the live
// client is in.
func NewStub() *StubClient { return &StubClient{} }

// Login returns ErrNotImplemented.
func (*StubClient) Login(context.Context, Credentials) error { return ErrNotImplemented }

// Vehicles returns ErrNotImplemented.
func (*StubClient) Vehicles(context.Context) ([]Vehicle, error) { return nil, ErrNotImplemented }

// State returns ErrNotImplemented.
func (*StubClient) State(context.Context, string) (*State, error) { return nil, ErrNotImplemented }

// Compile-time assertion: StubClient satisfies Client.
var _ Client = (*StubClient)(nil)
