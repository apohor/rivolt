package db

import (
	"fmt"
	"strings"
	"time"
)

// What a vehicle is doing now, for the admin pages: driving, charging, or neither. Both read the recorder's own open
// rows, the same ones the driver app's "now" card reads (internal/api/now_live.go), so the admin site and the app agree:
//
//   - driving: a live drive row still marked open (metadata.open: rivolt_drive_open_live), written within LiveMaxAge;
//   - charging: a live charge row in an open state (charges.IsOpenLiveFinalState), written within LiveMaxAge.
//
// The recorder rewrites both rows every few seconds while the truck streams. An older open row is a stalled feed or an
// orphan the janitor has not closed yet: it is not shown as live. Each set is read once per query from a partial index
// that holds only the open rows, never a scan: drives_open_live_idx (0140, its predicate rivolt_drive_open_live of
// 0139, which the query repeats) and charges_user_open_live (0012).

// LiveMaxAge is how old the recorder's last write to an open drive or charge row may be and still count as now
// (api.nowLiveMaxAge; TestLiveMaxAgeMatchesNowCard pins the two together).
const LiveMaxAge = 15 * time.Minute

// OpenLiveChargeStates is the charges.final_state whitelist of an open session: the predicate of the partial index
// charges_user_open_live (0012). charges.openLiveFinalStates is the recorder's copy; TestOpenLiveStatesMatchAdmin in
// that package holds the two equal.
func OpenLiveChargeStates() []string {
	return []string{"charging_active", "charging_ready", "charging_connecting", "waiting_on_charger"}
}

var openLiveChargeStates = "('" + strings.Join(OpenLiveChargeStates(), "', '") + "')"

// liveDrives selects (user_id, vehicle_id) of every vehicle driving now. p is the LiveMaxAge interval parameter.
func liveDrives(p string) string {
	return fmt.Sprintf(`SELECT user_id, vehicle_id FROM drives
	 WHERE rivolt_drive_open_live(source, metadata) AND ended_at > now() - %s::interval`, p)
}

// liveCharges selects (user_id, vehicle_id) of every vehicle charging now. p is the LiveMaxAge interval parameter.
func liveCharges(p string) string {
	return fmt.Sprintf(`SELECT user_id, vehicle_id FROM charges
	 WHERE source = 'live' AND final_state IN %s AND ended_at > now() - %s::interval`, openLiveChargeStates, p)
}

// vehicleDriving is true when the vehicle (its user_id and id columns) is driving now. The set is uncorrelated, so
// Postgres builds it once per query (a hashed subplan), not once per row.
func vehicleDriving(userCol, vehicleCol, p string) string {
	return fmt.Sprintf(`((%s, %s) IN (%s))`, userCol, vehicleCol, liveDrives(p))
}

// vehicleCharging is true when the vehicle is charging now (built once per query, as vehicleDriving).
func vehicleCharging(userCol, vehicleCol, p string) string {
	return fmt.Sprintf(`((%s, %s) IN (%s))`, userCol, vehicleCol, liveCharges(p))
}

// liveAgeSQL is LiveMaxAge as an SQL interval literal, for queries whose parameters are already numbered by others.
var liveAgeSQL = fmt.Sprintf("'%d seconds'", int(LiveMaxAge/time.Second))

// liveUsers selects the ids of users with a vehicle driving or charging now.
func liveUsers(p string) string {
	return `SELECT user_id FROM (` + liveDrives(p) + `) ld UNION SELECT user_id FROM (` + liveCharges(p) + `) lc`
}

// StuckSessionAfter is how long an open live drive or charge row may go unwritten before the Errors page calls it
// stuck. The recorder's janitor takes such rows up after an hour, sweeping every 10 minutes (rivian.StaleSessionAfter,
// rivian.StaleSweepInterval), so a row it looks after is never older than 1 h 10 min; this leaves two sweeps on top
// (TestStuckAfterOutlastsJanitor). The janitor runs only while a pod streams the account, so a stuck row usually
// means nothing streams it.
const StuckSessionAfter = 90 * time.Minute

// stuckSessionUsers selects (user_id, at) of every open live drive or charge last written more than p ago: drives
// from the partial index of open rows (drives_open_live_idx, 0140, whose predicate is rivolt_drive_open_live), charges
// from charges_user_open_live (0012).
func stuckSessionUsers(p string) string {
	return fmt.Sprintf(`SELECT user_id, ended_at AS at FROM drives WHERE rivolt_drive_open_live(source, metadata) AND ended_at < now() - %s::interval
	 UNION ALL
	 SELECT user_id, ended_at FROM charges WHERE source = 'live' AND final_state IN %s AND ended_at < now() - %s::interval`, p, openLiveChargeStates, p)
}
