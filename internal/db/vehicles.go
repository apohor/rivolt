package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/fence"
	"github.com/apohor/rivolt/internal/recordgate"
)

// VehicleResolver translates Rivian gateway vehicle-id strings
// (e.g. "01-000000000") into the internal vehicles.id UUID, creating
// the row on first sight. Results are cached in-process so the hot
// path (per-sample writes) doesn't hit the DB on every call.
//
// Safe for concurrent use.
type VehicleResolver struct {
	db     *sql.DB
	userID uuid.UUID

	mu    sync.RWMutex
	cache map[string]uuid.UUID // rivianVehicleID -> internal UUID
}

// NewVehicleResolver builds a resolver scoped to a single user.
func NewVehicleResolver(d *sql.DB, userID uuid.UUID) *VehicleResolver {
	return &VehicleResolver{
		db:     d,
		userID: userID,
		cache:  make(map[string]uuid.UUID),
	}
}

// Resolve returns the internal UUID for a Rivian vehicle-id string,
// upserting a bare vehicles row (user_id + rivian_vehicle_id) on
// first sight. Empty rivianID is an error — the stores should never
// be asked to write a row with no vehicle association.
func (r *VehicleResolver) Resolve(ctx context.Context, rivianID string) (uuid.UUID, error) {
	if rivianID == "" {
		return uuid.Nil, fmt.Errorf("vehicles: rivian id is empty")
	}
	r.mu.RLock()
	id, ok := r.cache[rivianID]
	r.mu.RUnlock()
	if ok {
		return id, nil
	}
	// Upsert and read back. ON CONFLICT DO UPDATE ... RETURNING id
	// gives us a one-round-trip path whether the row is new or
	// already exists, since DO NOTHING's RETURNING would be empty
	// on the conflict case.
	var got uuid.UUID
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO vehicles (user_id, rivian_vehicle_id)
		VALUES ($1, $2)
		ON CONFLICT (user_id, rivian_vehicle_id) DO UPDATE
			SET updated_at = vehicles.updated_at
		RETURNING id
	`, r.userID, rivianID).Scan(&got)
	if err != nil {
		return uuid.Nil, fmt.Errorf("vehicles resolve %q: %w", rivianID, err)
	}
	r.mu.Lock()
	r.cache[rivianID] = got
	r.mu.Unlock()
	return got, nil
}

// RivianID returns the Rivian gateway string for an internal UUID.
// Used by readers that need to present vehicle_id in the API shape
// the UI expects. Uncached — read-path uses are not hot enough to
// justify an inverse cache.
func (r *VehicleResolver) RivianID(ctx context.Context, id uuid.UUID) (string, error) {
	var s string
	err := r.db.QueryRowContext(ctx,
		`SELECT rivian_vehicle_id FROM vehicles WHERE id = $1`, id).Scan(&s)
	return s, err
}

// OwnsRivianID reports whether the given user owns a vehicle
// registered under the given Rivian gateway vehicle-id.
//
// This is deliberately a plain SELECT (no upsert) so ownership
// probing can't be used to silently provision rows in another
// user's vehicles set — the write path goes through
// VehicleResolver.Resolve, which is user-scoped by construction.
//
// Used by the HTTP ownership middleware as the single seam that
// decides whether /api/state/{vehicleID} and friends are allowed
// to touch Rivian upstream on behalf of the session user. False
// with nil error means "not yours" and the caller must return 404
// (not 403) so enumerating vehicle-ids doesn't leak existence.
func OwnsRivianID(ctx context.Context, d *sql.DB, userID uuid.UUID, rivianID string) (bool, error) {
	if rivianID == "" || userID == uuid.Nil {
		return false, nil
	}
	var one int
	err := d.QueryRowContext(ctx, `
		SELECT 1 FROM vehicles
		WHERE user_id = $1 AND rivian_vehicle_id = $2
		LIMIT 1
	`, userID, rivianID).Scan(&one)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, fmt.Errorf("vehicles ownership check: %w", err)
	}
	return true, nil
}

// ListSubscribableVehicleIDs returns every Rivian gateway vehicle-id
// whose owner currently has a stored Rivian session, i.e. a vehicle we
// have any business holding a subscription lease for.
//
// This is the lease coordinator's authoritative set (SetAuthoritative):
// a lease whose vehicle is absent from it is reaped and unsubscribed.
// Gating on the *stored session* - not merely the vehicles row - is
// what makes disconnect take effect across replicas. Logout deletes the
// user_secrets 'rivian.session' row; on the next reconcile every pod
// sees the vehicle drop out of this set and tears the WS subscription
// down within one cycle. Without it, a logout on one pod left the
// lease-owning pod streaming from its in-memory session until the next
// restart happened to land on it (a user kept being recorded for days
// after disconnecting).
//
// The session predicate is byte-identical to ListUsersWithRivianSession
// (the boot hydrate), so what gets a monitor at startup and what stays
// leased can never disagree. Synthetic electrafi-<hash> import rows are
// excluded - they're not real gateway VINs and never carry a session.
func ListSubscribableVehicleIDs(ctx context.Context, d *sql.DB) ([]string, error) {
	if d == nil {
		return nil, nil
	}
	// With the Pro-only model on (internal/recordgate), a vehicle is subscribable only while one of its owners with a session is allowed to
	// record: a shared truck stays while any member is, and leaves with the last one (docs/PRO_ONLY_MODEL.md section 4).
	q := `
		SELECT DISTINCT v.rivian_vehicle_id
		FROM vehicles v
		JOIN user_secrets s
		  ON s.user_id = v.user_id
		 AND s.name = 'rivian.session'` + recordgate.Join("v.user_id") + `
		WHERE v.rivian_vehicle_id <> ''
		  AND v.rivian_vehicle_id NOT LIKE 'electrafi-%'` + recordgate.And()
	rows, err := d.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list subscribable vehicles: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var vid string
		if err := rows.Scan(&vid); err != nil {
			return nil, fmt.Errorf("list subscribable vehicles scan: %w", err)
		}
		out = append(out, vid)
	}
	return out, rows.Err()
}

// VehicleSummary is the per-user vehicle metadata exposed to
// /api/vehicles/owned (the import-picker source). It deliberately
// omits operational fields (created_at, updated_at) the SPA doesn't
// need — keeping the wire shape narrow makes the picker dropdown
// trivially serialisable.
type VehicleSummary struct {
	ID              uuid.UUID `json:"id"`
	RivianVehicleID string    `json:"rivian_vehicle_id"`
	VIN             string    `json:"vin,omitempty"`
	DisplayName     string    `json:"display_name,omitempty"`
	Model           string    `json:"model,omitempty"`
	ModelYear       int       `json:"model_year,omitempty"`
	PackKWh         float64   `json:"pack_kwh,omitempty"`
}

// ListUserVehicles returns every real vehicle row owned by userID,
// excluding the legacy `electrafi-<hash>` synthetic rows left over
// from earlier importers. Synthetic rows linger in existing installs
// because their drives/charges/samples still reference them; we
// hide them from the picker so a fresh import can only land on a
// Rivian-linked vehicle.
func ListUserVehicles(ctx context.Context, d *sql.DB, userID uuid.UUID) ([]VehicleSummary, error) {
	if d == nil || userID == uuid.Nil {
		return nil, nil
	}
	rows, err := d.QueryContext(ctx, `
		SELECT id,
		       COALESCE(rivian_vehicle_id, ''),
		       COALESCE(vin, ''),
		       COALESCE(display_name, ''),
		       COALESCE(model, ''),
		       COALESCE(model_year, 0),
		       COALESCE(pack_kwh, 0)
		  FROM vehicles
		 WHERE user_id = $1
		   AND rivian_vehicle_id NOT LIKE 'electrafi-%'
		 ORDER BY display_name NULLS LAST, rivian_vehicle_id
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("list user vehicles: %w", err)
	}
	defer rows.Close()
	var out []VehicleSummary
	for rows.Next() {
		var v VehicleSummary
		if err := rows.Scan(&v.ID, &v.RivianVehicleID, &v.VIN, &v.DisplayName, &v.Model, &v.ModelYear, &v.PackKWh); err != nil {
			return nil, fmt.Errorf("scan user vehicle: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// VehicleProfile is the user-editable per-vehicle context the
// efficiency analyzer factors into its breakdown. Persisted as
// the "profile" sub-key of the vehicles.metadata JSONB column;
// chosen over typed columns so future fields (e.g. windshield
// state, modified suspension) don't need migrations.
//
// Field semantics:
//   - TireType: "all_season" | "all_terrain" | "winter" | "summer".
//     Empty string means "unset" — the analyzer ignores it.
//   - WheelInches: 0 means unset. Rivian R1 ships 20/21/22.
//   - Accessories: free-form list ("roof_rack", "bike_rack",
//     "rooftop_tent", "ski_box", etc.). Order is not significant.
//   - DefaultExtraLoadLb: persistent extra cargo carried on most
//     drives (e.g. tools, child seat). The per-drive form on the
//     efficiency card adds to this for trip-specific cargo.
//   - FrequentlyTows: hint that the vehicle is regularly used to
//     tow. Doesn't affect the per-drive towing flag, which the
//     analyzer reads independently.
//   - TirePlacardPSI: door-jamb placard pressure in psi. Optional
//     (0 = unset). When supplied, the efficiency prompt cites the
//     delta between current and placard so the model can confidently
//     attribute a "Low tire pressure" factor instead of guessing the
//     placard from generic priors. The user reads this off their
//     door-jamb sticker once.
type VehicleProfile struct {
	TireType           string   `json:"tire_type,omitempty"`
	WheelInches        int      `json:"wheel_inches,omitempty"`
	Accessories        []string `json:"accessories,omitempty"`
	DefaultExtraLoadLb float64  `json:"default_extra_load_lb,omitempty"`
	FrequentlyTows     bool     `json:"frequently_tows,omitempty"`
	TirePlacardPSI     float64  `json:"tire_placard_psi,omitempty"`
	// NativeNACS overrides the model-year heuristic for whether the
	// car has a native NACS port. nil = auto (model_year >= 2026 →
	// native), true = native, false = CCS (needs Tesla adapter).
	NativeNACS *bool `json:"native_nacs,omitempty"`
}

// GetVehicleProfile reads the "profile" sub-key from the given
// vehicle's metadata JSONB. Returns a zero VehicleProfile (not nil)
// when the key is missing or the row has no metadata — callers can
// treat the zero value as "unset" without nil-checking each field.
//
// userID-scoped: a row owned by a different user returns sql.ErrNoRows
// to the caller, which the API layer translates to 404.
func GetVehicleProfile(ctx context.Context, d *sql.DB, userID, vehicleID uuid.UUID) (VehicleProfile, error) {
	var p VehicleProfile
	if d == nil || userID == uuid.Nil || vehicleID == uuid.Nil {
		return p, sql.ErrNoRows
	}
	var raw []byte
	err := d.QueryRowContext(ctx, `
		SELECT COALESCE(metadata->'profile', '{}'::jsonb)::text
		  FROM vehicles
		 WHERE id = $1 AND user_id = $2
	`, vehicleID, userID).Scan(&raw)
	if err != nil {
		return p, err
	}
	if len(raw) == 0 || string(raw) == "{}" {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("vehicle profile decode: %w", err)
	}
	return p, nil
}

// SetVehicleProfile writes the profile struct into the
// vehicles.metadata JSONB at the "profile" key, preserving any
// other top-level metadata fields the row may hold.
func SetVehicleProfile(ctx context.Context, d *sql.DB, userID, vehicleID uuid.UUID, p VehicleProfile) error {
	if d == nil || userID == uuid.Nil || vehicleID == uuid.Nil {
		return sql.ErrNoRows
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("vehicle profile encode: %w", err)
	}
	res, err := d.ExecContext(ctx, `
		UPDATE vehicles
		   SET metadata = COALESCE(metadata, '{}'::jsonb) || jsonb_build_object('profile', $3::jsonb),
		       updated_at = NOW()
		 WHERE id = $1 AND user_id = $2
	`, vehicleID, userID, string(raw))
	if err != nil {
		return fmt.Errorf("vehicle profile update: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// VehicleSync is what a Rivian sync knows about one vehicle. Zero values
// mean "not known": they never overwrite a stored value.
type VehicleSync struct {
	RivianID  string
	VIN       string
	Name      string
	Model     string
	ModelYear int
	// Trim is Rivian's trimOption.optionId (e.g. "PKG-ADV", "LRG-DM-PRFM"):
	// InferPackKWh and the pack-health "documented" figure key on it.
	Trim string
	// PackKWh is the InferPackKWh guess; it only seeds a null pack_kwh,
	// because the vehicle-reported capacity may already be stored.
	PackKWh  float64
	ImageURL string
	// Info is the JSON of what only Rivian's vehicle list and image service carry (trim name, make, the image gallery), stored in
	// vehicles.metadata under "vehicle_info" so /api/vehicles can answer from Postgres on any pod. Merged key by key; empty keeps what is stored.
	Info json.RawMessage
}

// UpsertVehicleFromSync creates or refreshes the vehicles row for one
// vehicle the user owns. Existing values are kept when the sync has none
// (COALESCE), including trim and image_url, which the upsert used to drop.
// With a fence token in ctx (the monitor's vehicle-info hook) the write
// carries the group lease and a refused one is fence.ErrFenced; connect
// and /api/vehicles call it without one, as before.
func UpsertVehicleFromSync(ctx context.Context, d *sql.DB, userID uuid.UUID, v VehicleSync) error {
	_, err := fence.Exec(ctx, d, `
		INSERT INTO vehicles (user_id, rivian_vehicle_id, vin, display_name, model, model_year, trim, pack_kwh, image_url, metadata)
		SELECT $1::uuid, $2::text, NULLIF($3::text, ''), NULLIF($4::text, ''), NULLIF($5::text, ''), NULLIF($6::int, 0),
		       NULLIF($7::text, ''), NULLIF($8::double precision, 0), NULLIF($9::text, ''),
		       CASE WHEN NULLIF($10::text, '') IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('vehicle_info', NULLIF($10::text, '')::jsonb) END
		 WHERE `+fence.OK+`
		ON CONFLICT (user_id, rivian_vehicle_id) DO UPDATE SET
			vin          = COALESCE(EXCLUDED.vin,          vehicles.vin),
			display_name = COALESCE(EXCLUDED.display_name, vehicles.display_name),
			model        = COALESCE(EXCLUDED.model,        vehicles.model),
			model_year   = COALESCE(EXCLUDED.model_year,   vehicles.model_year),
			trim         = COALESCE(EXCLUDED.trim,         vehicles.trim),
			image_url    = COALESCE(EXCLUDED.image_url,    vehicles.image_url),
			-- Keep an existing pack_kwh: it may be the vehicle-reported
			-- capacity (write-through from observeBatteryCapacity), which
			-- must not be clobbered by InferPackKWh. Only seed when null.
			pack_kwh     = COALESCE(vehicles.pack_kwh,     EXCLUDED.pack_kwh),
			-- vehicle_info is merged key by key when given (a login's list has no images and must not drop the gallery the owner stored); the
			-- rest of metadata (profile, ota) is untouched.
			metadata     = CASE WHEN NULLIF($10::text, '') IS NULL THEN vehicles.metadata
			                    ELSE vehicles.metadata || jsonb_build_object('vehicle_info',
			                         COALESCE(vehicles.metadata->'vehicle_info', '{}'::jsonb) || NULLIF($10::text, '')::jsonb) END,
			updated_at   = NOW()
	`, userID, v.RivianID, v.VIN, v.Name, v.Model, v.ModelYear, v.Trim, v.PackKWh, v.ImageURL, string(v.Info))
	return err
}

// VehicleAPIRow is one vehicle as /api/vehicles serves it from Postgres: the columns the sync keeps current plus the stored "vehicle_info"
// (trim name, make, image gallery).
type VehicleAPIRow struct {
	RivianVehicleID string
	VIN             string
	DisplayName     string
	Model           string
	ModelYear       int
	Trim            string
	PackKWh         float64
	ImageURL        string
	Info            json.RawMessage
}

// ListUserVehiclesForAPI returns the user's real vehicles in the order they were first stored (the order Rivian listed them),
// without the legacy electrafi-<hash> rows.
func ListUserVehiclesForAPI(ctx context.Context, d *sql.DB, userID uuid.UUID) ([]VehicleAPIRow, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT rivian_vehicle_id, COALESCE(vin,''), COALESCE(display_name,''), COALESCE(model,''), COALESCE(model_year,0), COALESCE(trim,''),
		       COALESCE(pack_kwh,0), COALESCE(image_url,''), metadata->'vehicle_info'
		  FROM vehicles
		 WHERE user_id = $1 AND rivian_vehicle_id <> '' AND rivian_vehicle_id NOT LIKE 'electrafi-%'
		 ORDER BY created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []VehicleAPIRow
	for rows.Next() {
		var r VehicleAPIRow
		var info []byte
		if err := rows.Scan(&r.RivianVehicleID, &r.VIN, &r.DisplayName, &r.Model, &r.ModelYear, &r.Trim, &r.PackKWh, &r.ImageURL, &info); err != nil {
			return nil, err
		}
		r.Info = json.RawMessage(info)
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetVehiclePackKWh mirrors the vehicle-reported pack capacity into
// vehicles.pack_kwh (the monitor's battery-capacity hook), only touching a
// row whose value differs. The hook's context carries the group's fence
// token, so a pod that lost the group writes nothing (fence.ErrFenced).
func SetVehiclePackKWh(ctx context.Context, d *sql.DB, userID uuid.UUID, rivianID string, kwh float64) error {
	_, err := fence.Exec(ctx, d, `
		UPDATE vehicles SET pack_kwh = $3, updated_at = NOW()
		 WHERE user_id = $1 AND rivian_vehicle_id = $2 AND (pack_kwh IS NULL OR pack_kwh <> $3) AND `+fence.OK, userID, rivianID, kwh)
	return err
}

// SetVehicleImageURL stores the hero image once the (slower) image lookup
// has landed, only touching a row whose value differs.
func SetVehicleImageURL(ctx context.Context, d *sql.DB, userID uuid.UUID, rivianID, url string) error {
	if url == "" {
		return nil
	}
	_, err := d.ExecContext(ctx, `
		UPDATE vehicles SET image_url = $3, updated_at = NOW()
		 WHERE user_id = $1 AND rivian_vehicle_id = $2 AND image_url IS DISTINCT FROM $3
	`, userID, rivianID, url)
	return err
}

// ClearVehiclePictures removes the hero image and the stored gallery (and the synced marker that went with it) from a row, for a replay
// vehicle whose pictures were switched off: the upsert keeps what it is not given, so removal needs its own write. Only touches a row that
// has any.
func ClearVehiclePictures(ctx context.Context, d *sql.DB, userID uuid.UUID, rivianID string) error {
	_, err := d.ExecContext(ctx, `
		UPDATE vehicles
		   SET image_url = NULL,
		       metadata = CASE WHEN jsonb_exists(metadata, 'vehicle_info')
		                       THEN jsonb_set(metadata, '{vehicle_info}', (metadata->'vehicle_info') - 'images' - 'synced')
		                       ELSE metadata END,
		       updated_at = NOW()
		 WHERE user_id = $1 AND rivian_vehicle_id = $2
		   AND (image_url IS NOT NULL OR jsonb_exists_any(COALESCE(metadata->'vehicle_info', '{}'::jsonb), ARRAY['images','synced']))
	`, userID, rivianID)
	return err
}

// The OTA release details (current and available version with release-notes
// links) live in vehicles.metadata under "ota", beside "profile": it is
// per-vehicle data that dies with the row, so no new table. The sync also
// records "ota_attempt_at" there as its once-a-day claim.

// OTAUnavailableBackoff is how long a vehicle Rivian won't give OTA details
// for (FORBIDDEN or unsupported, e.g. some R2s) is left alone.
const OTAUnavailableBackoff = 7 * 24 * time.Hour

// ListVehicleOTAs returns the stored OTA details by rivian_vehicle_id for
// the user's vehicles that have any.
func ListVehicleOTAs(ctx context.Context, d *sql.DB, userID uuid.UUID) (map[string]json.RawMessage, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT rivian_vehicle_id, metadata->'ota' FROM vehicles
		 WHERE user_id = $1 AND metadata ? 'ota'`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]json.RawMessage{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		out[id] = json.RawMessage(raw)
	}
	return out, rows.Err()
}

// ListUserRivianVehicleIDs returns the user's rivian_vehicle_id values.
func ListUserRivianVehicleIDs(ctx context.Context, d *sql.DB, userID uuid.UUID) ([]string, error) {
	rows, err := d.QueryContext(ctx, `SELECT rivian_vehicle_id FROM vehicles WHERE user_id = $1 ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
