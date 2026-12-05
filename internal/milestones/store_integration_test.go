//go:build integration

package milestones

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/testpg"
)

// The catch-up checks vehicles that drove or charged recently. A repair's shared-vehicle copy (metadata "shared_backfill") is not
// the account's activity: a vehicle whose only recent drive or charge is a copy is not listed, so the catch-up announces nothing
// for it (the lease milestone needs no drive at all). A vehicle with its own recent drive or charge still is.
func TestVehicles_SharedCopyIsNotActivity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	uid, err := db.EnsureUser(ctx, pool, "ms-shared-copy")
	if err != nil {
		t.Fatal(err)
	}
	veh := func(rid string) uuid.UUID {
		var id uuid.UUID
		if err := pool.QueryRowContext(ctx, `INSERT INTO vehicles (user_id, rivian_vehicle_id, model) VALUES ($1,$2,'R1S') RETURNING id`, uid, rid).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	copyDrive, copyCharge, ownDrive, ownCharge := veh("ms-copy-drive"), veh("ms-copy-charge"), veh("ms-own-drive"), veh("ms-own-charge")
	end := time.Now().Add(-time.Hour)
	mark := `{"shared_backfill": {"batch": "b", "from": "f"}}`
	exec := func(q string, args ...any) {
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	drive := func(v uuid.UUID, md string) {
		exec(`INSERT INTO drives (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata) VALUES ($1,$2,$3,$4,$5,'live',$6::jsonb)`,
			uid, v, uuid.NewString(), end.Add(-time.Hour), end, md)
	}
	charge := func(v uuid.UUID, md string) {
		exec(`INSERT INTO charges (user_id, vehicle_id, external_id, started_at, ended_at, source, metadata) VALUES ($1,$2,$3,$4,$5,'live',$6::jsonb)`,
			uid, v, uuid.NewString(), end.Add(-time.Hour), end, md)
	}
	drive(copyDrive, mark)
	charge(copyCharge, mark)
	drive(ownDrive, `{}`)
	charge(ownCharge, `{}`)

	vs, err := NewStore(pool).Vehicles(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]bool{}
	for _, v := range vs {
		got[v.ID] = true
	}
	for name, c := range map[string]struct {
		id   uuid.UUID
		want bool
	}{
		"only a copied drive":  {copyDrive, false},
		"only a copied charge": {copyCharge, false},
		"its own drive":        {ownDrive, true},
		"its own charge":       {ownCharge, true},
	} {
		if got[c.id] != c.want {
			t.Errorf("vehicle with %s: listed = %v, want %v", name, got[c.id], c.want)
		}
	}
}
