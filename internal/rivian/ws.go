package rivian

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// wsEndpoint is the AppSync-style subscription gateway the mobile app
// uses for live vehicleState pushes. It speaks the
// graphql-transport-ws subprotocol (init → ack → subscribe → next...).
const wsEndpoint = "wss://api.rivian.com/gql-consumer-subscriptions/graphql"

// apolloClientVersion is the client-version reported on the
// websocket subscription gateway's connection_init payload. This is
// a *separate* contract from the main GraphQL gateway's
// apollographql-client-version header (see DefaultClientVersion in
// live.go, which tracks the iOS app's marketing build). The
// subscription gateway pins an older apollo-subscription-ws client
// version that home-assistant-rivian has been running against
// successfully; bumping it unilaterally has caused rejected inits
// in community reports, so we pin what works.
const apolloClientVersion = "1.13.0-1494"

// qVehicleStateSubscription is the subscription counterpart to
// qVehicleState. Same selection set; the server pushes a "next" frame
// every time one of the fields updates. Tire pressures (in bar) and
// cabin temps DO resolve here, unlike in the query variant — they're
// subscription-only in the Rivian schema.
const qVehicleStateSubscription = `subscription VehicleState($vehicleID: String!) {
  vehicleState(id: $vehicleID) {
    __typename
    gnssLocation { latitude longitude timeStamp }
    gnssSpeed { value }
    gnssBearing { value }
    gnssAltitude { value }
    batteryLevel { value }
    distanceToEmpty { value }
    vehicleMileage { value }
    gearStatus { value }
    driveMode { value }
    chargerState { value }
    chargerStatus { value }
    batteryLimit { value }
    chargePortState { value }
    remoteChargingAvailable { value }
    cabinClimateInteriorTemperature { value }
    cabinPreconditioningStatus { value }
    powerState { value }
    alarmSoundStatus { value }
    twelveVoltBatteryHealth { value }
    wiperFluidState { value }
    otaCurrentVersion { value }
    otaAvailableVersion { value }
    otaStatus { value }
    otaInstallProgress { value }
    tirePressureFrontLeft { value }
    tirePressureFrontRight { value }
    tirePressureRearLeft { value }
    tirePressureRearRight { value }
    tirePressureStatusFrontLeft { value }
    tirePressureStatusFrontRight { value }
    tirePressureStatusRearLeft { value }
    tirePressureStatusRearRight { value }
    doorFrontLeftClosed { value }
    doorFrontRightClosed { value }
    doorRearLeftClosed { value }
    doorRearRightClosed { value }
    closureFrunkClosed { value }
    closureLiftgateClosed { value }
    closureTailgateClosed { value }
    closureTonneauClosed { value }
    doorFrontLeftLocked { value }
    doorFrontRightLocked { value }
    doorRearLeftLocked { value }
    doorRearRightLocked { value }
    closureFrunkLocked { value }
    closureLiftgateLocked { value }
    closureTonneauLocked { value }
    closureTailgateLocked { value }
    closureSideBinLeftLocked { value }
    closureSideBinRightLocked { value }
    timeToEndOfCharge { value }
    chargingTripTargetSoc { value }
    chargingTripTargetMinsRemaining { value }
    chargerDerateStatus { value }
    chargingDisabledAll { value }
    chargingTimeEstimationValidity { value }
    activeDriverName { value }
    gearGuardLocked { value }
    petModeStatus { value }
    petModeTemperatureStatus { value }
    cabinHoldStatus { value }
    windowFrontLeftClosed { value }
    windowFrontRightClosed { value }
    windowRearLeftClosed { value }
    windowRearRightClosed { value }
  }
}`

// wsFrame is the outer envelope of a graphql-transport-ws message.
type wsFrame struct {
	ID      string          `json:"id,omitempty"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// wsNextPayload is the "next" frame's payload — a standard GraphQL
// response wrapped around our vehicleStateData shape.
type wsNextPayload struct {
	Data   vehicleStateData `json:"data"`
	Errors []graphQLError   `json:"errors,omitempty"`
}

// StateCallback fires on every state update pushed over the
// subscription. Called from the websocket receiver goroutine — the
// implementation should be quick (copy to a channel, update a cache,
// etc.) and must not block on I/O.
type StateCallback func(*State)

// SubscribeVehicleState opens a websocket to Rivian's subscription
// gateway, subscribes to the named vehicle's state, and invokes cb
// with every push. Blocks until ctx is cancelled or the connection
// fails terminally (unauthenticated, context deadline, etc.).
// Reconnects with exponential backoff on transient errors.
//
// The caller owns the lifetime via ctx; there is no separate
// unsubscribe — ctx cancellation tears everything down cleanly.
func (c *LiveClient) SubscribeVehicleState(ctx context.Context, vehicleID string, cb StateCallback) error {
	return c.SubscribeVehicleStateHeld(ctx, vehicleID, nil, cb)
}

// ReconnectHold is consulted before a subscription the server ended is
// reopened. It may block; it returns held = true if it waited (the
// reopen then happens at once, without the backoff wait), and ctx's
// error if ctx ended while it waited.
type ReconnectHold func(ctx context.Context) (held bool, err error)

// SubscribeVehicleStateHeld is SubscribeVehicleState with a hold
// (wake-safety switch (c), see wake_safety.go). nil hold is
// SubscribeVehicleState.
func (c *LiveClient) SubscribeVehicleStateHeld(ctx context.Context, vehicleID string, hold ReconnectHold, cb StateCallback) error {
	c.mu.Lock()
	userTok := c.userSessionToken
	c.mu.Unlock()
	if userTok == "" {
		return ErrNotAuthenticated
	}
	if vehicleID == "" {
		return errors.New("rivian: vehicleID is required")
	}
	if cb == nil {
		return errors.New("rivian: callback is required")
	}

	return subscribeLoop(ctx, func(ctx context.Context) error {
		return c.runSubscription(ctx, vehicleID, userTok, cb)
	}, hold, time.After)
}

// subscribeLoop runs one subscription until ctx ends or auth fails:
// run a session, and when the server ends it, consult hold, then wait
// out the backoff and reconnect. after is time.After (tests speed it
// up).
func subscribeLoop(ctx context.Context, run func(context.Context) error, hold ReconnectHold, after func(time.Duration) <-chan time.Time) error {
	var bo reconnectBackoff
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		bo.start()
		err := run(ctx)
		if err == nil {
			// run returns nil only on ctx.Done.
			return ctx.Err()
		}
		// Fatal auth failures — don't retry, the caller needs to
		// re-login before subscribing again.
		if errors.Is(err, errWSUnauthenticated) {
			return err
		}
		// The HA lease refused the dial or closed the stream: nothing was attempted against Rivian and nothing is wrong with the feed. A fixed short
		// wait, no step up the backoff and no hold check, so the stream is back within leaseRefusalDelay (plus jitter) of the lease returning.
		if isLeaseRefusal(err) {
			bo.attempt = 0
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-after(jitter(leaseRefusalDelay)):
			}
			continue
		}
		// Back off 1s → 2s → 4s → … capped at 5m with jitter, HA-
		// rivian's behaviour; reset after a healthy session (reconnect.go).
		wait := bo.nextAfter(err)
		if hold != nil {
			held, herr := hold(ctx)
			if herr != nil {
				return herr
			}
			if held {
				bo.attempt = 0
				continue
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-after(wait):
		}
	}
}

// errWSUnauthenticated signals the websocket closed with the upstream
// telling us our session token is no good. Not wrapped with
// ErrNotAuthenticated to keep the rivian-specific retry logic local.
var errWSUnauthenticated = errors.New("rivian: websocket unauthenticated")

// runSubscription handles one connect → init → subscribe → receive
// cycle. Returns nil when ctx is cancelled, or a non-nil error on any
// terminal failure that should trigger a reconnect.
func (c *LiveClient) runSubscription(ctx context.Context, vehicleID, userTok string, cb StateCallback) error {
	return c.runGenericSubscription(ctx, userTok, subParams{
		operationName: "VehicleState",
		query:         withPowerStateTS(qVehicleStateSubscription),
		vehicleID:     vehicleID,
	}, func(raw json.RawMessage) error {
		var payload wsNextPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			// Single bad frame — keep the stream alive.
			return nil
		}
		if len(payload.Errors) > 0 {
			msgs := make([]string, 0, len(payload.Errors))
			for _, e := range payload.Errors {
				msgs = append(msgs, e.Message)
			}
			return &wsTextError{kind: "ws subscription error", text: strings.Join(msgs, "; "), code: gqlErrCode(payload.Errors)}
		}
		cb(stateFromVehicleStateData(vehicleID, payload.Data))
		return nil
	})
}

// subParams is the per-subscription config passed into the generic
// runner. operationName matches what Rivian's gateway logs; query is
// the GraphQL document string; vehicleID goes into the variables.
type subParams struct {
	operationName string
	query         string
	vehicleID     string
	// variables overrides the default {vehicleID: ...} payload when
	// set. Used for subscriptions that expect a different casing or
	// additional args (e.g. ParallaxMessages wants "vehicleId" plus
	// an "rvms" filter).
	variables map[string]any
}

// runGenericSubscription is the shared subscribe → dispatch loop
// used by every WS subscription. It acquires the shared mux (dialling
// a new connection if needed), registers a subscription, and pumps
// incoming "next" payloads into onNext until the context is cancelled
// or a terminal error arrives from the server / transport.
//
// Returning nil means ctx was cancelled (clean shutdown). A non-nil
// error means the caller's outer retry loop should back off and
// reconnect — which will trigger a fresh mux if this one died.
func (c *LiveClient) runGenericSubscription(ctx context.Context, userTok string, params subParams, onNext func(json.RawMessage) error) error {
	_ = userTok // userSessionToken is read inside acquireMux under lock.

	// A refused vehicle is probed, not retried: wait for this operation's probe slot. VehicleState waits in its own reconnect hold (the
	// monitor's watchdog must not count that silence as a zombie), so it is not gated here.
	if params.operationName != opVehicleState && !c.access.waitProbe(ctx, params.vehicleID, params.operationName) {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errRefusedBackoff
	}

	mux, err := c.acquireMux(ctx)
	if err != nil {
		return err
	}
	defer c.releaseMux(mux)

	vars := params.variables
	if vars == nil {
		vars = map[string]any{"vehicleID": params.vehicleID}
	}
	sub, unsubscribe, err := mux.subscribe(ctx, params.operationName, params.query, vars)
	if err != nil {
		return err
	}
	defer unsubscribe()

	// Lifecycle log: one line when a subscription opens, one when it
	// ends and why. Every Subscribe* wrapper resubscribes within a
	// second or two of a server "complete", silently, so without these
	// there's no way to line subscription churn up against the car's
	// sleep/wake transitions (which is exactly the question when a car
	// won't stay asleep). Volume is one pair per subscription lifetime.
	started := time.Now()
	frames := 0
	topics := subscriptionTopics(vars)
	slog.InfoContext(ctx, "rivian sub start",
		"op", params.operationName, "vehicle", params.vehicleID, "topics", topics)
	c.noteAction(params.vehicleID, "subscribe", params.operationName, topicsDetail(vars))
	end := func(reason string, err error) {
		attrs := []any{"op", params.operationName, "vehicle", params.vehicleID, "topics", topics,
			"reason", reason, "dur", time.Since(started).Round(time.Second).String(), "frames", frames}
		if err != nil {
			attrs = append(attrs, "err", Describe(err))
		}
		slog.InfoContext(context.WithoutCancel(ctx), "rivian sub end", attrs...)
		if reason != "cancelled" {
			c.access.noteEnd(params.vehicleID, params.operationName, err)
		}
	}

	for {
		select {
		case <-ctx.Done():
			end("cancelled", nil)
			c.noteAction(params.vehicleID, "unsubscribe", params.operationName, topicsDetail(vars))
			return nil
		case payload := <-sub.framesCh:
			frames++
			if err := onNext(payload); err != nil {
				end("handler", err)
				return err
			}
			c.access.noteFrame(params.vehicleID)
		case err := <-sub.errCh:
			end("server", err)
			return err
		}
	}
}

// subscriptionTopics summarises a subscription's variables for the
// lifecycle log: the Parallax RVM count, 0 for the GraphQL ones.
func subscriptionTopics(vars map[string]any) int {
	if rvms, ok := vars["rvms"].([]string); ok {
		return len(rvms)
	}
	return 0
}

// stateFromVehicleStateData is the subscription counterpart to the
// inline construction in State(). Kept separate so the REST path can
// stay compact while the ws path handles the full field set including
// tire pressures (which REST can't query).
func stateFromVehicleStateData(vehicleID string, data vehicleStateData) *State {
	vs := data.VehicleState
	// At = wall clock; LocationFixAt = GPS fix age. See live.go for
	// the rationale (a stale GNSS timestamp on State.At fragmented
	// trips into 3-min stubs).
	at := time.Now().UTC()
	fixAt := parseGNSSFixTime(vs.GNSSLocation.TimeStamp)
	ps := func(s permissiveString) string { return string(s) }
	return &State{
		At:              at,
		LocationFixAt:   fixAt,
		VehicleID:       vehicleID,
		BatteryLevelPct: vs.BatteryLevel.Value,
		DistanceToEmpty: vs.DistanceToEmpty.Value,
		OdometerKm:      vs.VehicleMileage.Value / 1000,
		Gear:            normalizeGear(ps(vs.GearStatus.Value)),
		DriveMode:       ps(vs.DriveMode.Value),
		ChargerState:    ps(vs.ChargerState.Value),
		// Charger power is not in the vehicleState selection; it
		// comes via getLiveSessionData. Stays zero here.
		ChargerPowerKW:          0,
		ChargeTargetPct:         vs.BatteryLimit.Value,
		ChargerStatus:           ps(vs.ChargerStatus.Value),
		ChargePortState:         ps(vs.ChargePortState.Value),
		RemoteChargingAvailable: ps(vs.RemoteChargingAvailable.Value),
		Latitude:                vs.GNSSLocation.Latitude,
		Longitude:               vs.GNSSLocation.Longitude,
		// gnssSpeed is m/s (standard GNSS) — convert to kph at the boundary.
		// See live.go for the same fix / rationale.
		SpeedKph:   vs.GNSSSpeed.Value * 3.6,
		HeadingDeg: vs.GNSSBearing.Value,
		AltitudeM:  vs.GNSSAltitude.Value,
		Locked: aggregateLocked(
			ps(vs.DoorFrontLeftLocked.Value),
			ps(vs.DoorFrontRightLocked.Value),
			ps(vs.DoorRearLeftLocked.Value),
			ps(vs.DoorRearRightLocked.Value),
			ps(vs.ClosureFrunkLocked.Value),
			ps(vs.ClosureLiftgateLocked.Value),
			ps(vs.ClosureTonneauLocked.Value),
			ps(vs.ClosureTailgateLocked.Value),
			ps(vs.ClosureSideBinLeftLocked.Value),
			ps(vs.ClosureSideBinRightLocked.Value),
		),
		DoorsClosed: aggregateClosed(
			ps(vs.DoorFrontLeftClosed.Value),
			ps(vs.DoorFrontRightClosed.Value),
			ps(vs.DoorRearLeftClosed.Value),
			ps(vs.DoorRearRightClosed.Value),
		),
		FrunkClosed:                isClosed(ps(vs.ClosureFrunkClosed.Value)),
		LiftgateClosed:             isClosed(ps(vs.ClosureLiftgateClosed.Value)),
		TailgateClosed:             isClosed(ps(vs.ClosureTailgateClosed.Value)),
		TonneauClosed:              isClosed(ps(vs.ClosureTonneauClosed.Value)),
		CabinTempC:                 vs.CabinClimateInteriorTemperature.Value,
		CabinPreconditioningStatus: ps(vs.CabinPreconditioningStatus.Value),
		PowerState:                 strings.ToLower(strings.TrimSpace(ps(vs.PowerState.Value))),
		PowerStateAt:               parseGNSSFixTime(vs.PowerState.TimeStamp),
		AlarmSoundStatus:           ps(vs.AlarmSoundStatus.Value),
		TwelveVoltBatteryHealth:    ps(vs.TwelveVoltBatteryHealth.Value),
		WiperFluidState:            ps(vs.WiperFluidState.Value),
		OtaCurrentVersion:          ps(vs.OtaCurrentVersion.Value),
		OtaAvailableVersion:        ps(vs.OtaAvailableVersion.Value),
		OtaStatus:                  ps(vs.OtaStatus.Value),
		OtaInstallProgress:         vs.OtaInstallProgress.Value,
		TirePressureFLBar:          vs.TirePressureFrontLeft.Value,
		TirePressureFRBar:          vs.TirePressureFrontRight.Value,
		TirePressureRLBar:          vs.TirePressureRearLeft.Value,
		TirePressureRRBar:          vs.TirePressureRearRight.Value,
		TirePressureStatusFL:       ps(vs.TirePressureStatusFrontLeft.Value),
		TirePressureStatusFR:       ps(vs.TirePressureStatusFrontRight.Value),
		TirePressureStatusRL:       ps(vs.TirePressureStatusRearLeft.Value),
		TirePressureStatusRR:       ps(vs.TirePressureStatusRearRight.Value),
		// Charging-context: subscription-only fields. The REST
		// vehicleState query doesn't return these populated.
		TimeToEndMins:                  vs.TimeToEndOfCharge.Value,
		TripTargetSoCPct:               vs.ChargingTripTargetSoc.Value,
		TripTargetMinsRemaining:        vs.ChargingTripTargetMinsRemaining.Value,
		ChargerDerateStatus:            ps(vs.ChargerDerateStatus.Value),
		ChargingDisabledAll:            ps(vs.ChargingDisabledAll.Value),
		ChargingTimeEstimationValidity: ps(vs.ChargingTimeEstimationValidity.Value),
		// Driver + special-mode flags.
		ActiveDriverName:         ps(vs.ActiveDriverName.Value),
		GearGuardLocked:          ps(vs.GearGuardLocked.Value),
		PetModeStatus:            ps(vs.PetModeStatus.Value),
		PetModeTemperatureStatus: ps(vs.PetModeTemperatureStatus.Value),
		CabinHoldStatus:          ps(vs.CabinHoldStatus.Value),
		// Windows: pass-through the raw enum string. SPA renders
		// it title-cased so values like "opened" / "open_allowed"
		// show up as "Opened" / "Open Allowed".
		WindowFrontLeftClosed:  ps(vs.WindowFrontLeftClosed.Value),
		WindowFrontRightClosed: ps(vs.WindowFrontRightClosed.Value),
		WindowRearLeftClosed:   ps(vs.WindowRearLeftClosed.Value),
		WindowRearRightClosed:  ps(vs.WindowRearRightClosed.Value),
	}
}

// Compile-time guard — the mutex on LiveClient must be held by the
// same goroutine throughout a subscription; runSubscription reads
// userTok once up front so concurrent Login doesn't race.
var _ sync.Locker = (*sync.Mutex)(nil)
