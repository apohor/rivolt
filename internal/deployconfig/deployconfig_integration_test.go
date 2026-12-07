//go:build integration

package deployconfig_test

import (
	"context"
	"testing"
	"time"

	"github.com/apohor/rivolt/internal/db"
	"github.com/apohor/rivolt/internal/deployconfig"
	"github.com/apohor/rivolt/internal/testpg"
)

// A pod's report replaces its earlier one, reads back newest first with the
// hidden settings still hidden, and a report older than Keep is dropped by
// the next write and never read.
func TestWriteAndLatest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	pool, err := db.Open(ctx, testpg.DSN(ctx, t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })

	vars := deployconfig.Collect([]string{"RIVOLT_SITE=lab", "RIVOLT_KEK=secret-kek"})
	if err := deployconfig.Write(ctx, pool, deployconfig.Report{Pod: "rivolt-api-1", Site: "lab", Role: "api", Version: "v1.0.0", Vars: vars}); err != nil {
		t.Fatal(err)
	}
	// An old pod, written straight in: past Keep.
	if _, err := pool.ExecContext(ctx, `INSERT INTO deploy_config_reports (pod, started_at) VALUES ('old-pod', now() - interval '8 days')`); err != nil {
		t.Fatal(err)
	}
	got, err := deployconfig.Latest(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Pod != "rivolt-api-1" {
		t.Fatalf("a report past Keep must not be read: %+v", got)
	}

	time.Sleep(10 * time.Millisecond)
	if err := deployconfig.Write(ctx, pool, deployconfig.Report{Pod: "rivolt-api-2", Site: "cloud", Role: "api", Version: "v1.0.1", Vars: vars}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := deployconfig.Write(ctx, pool, deployconfig.Report{Pod: "rivolt-api-1", Site: "lab", Role: "api", Version: "v1.0.2", AdminOnly: true, Vars: vars}); err != nil {
		t.Fatal(err)
	}
	var leaked int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM deploy_config_reports WHERE vars::text LIKE '%secret-kek%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("a hidden value reached the database: %d %v", leaked, err)
	}
	var old int
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM deploy_config_reports WHERE pod = 'old-pod'`).Scan(&old); err != nil || old != 0 {
		t.Fatalf("a write must drop reports past Keep: %d %v", old, err)
	}
	got, err = deployconfig.Latest(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Pod != "rivolt-api-1" || got[0].Version != "v1.0.2" || !got[0].AdminOnly || got[1].Pod != "rivolt-api-2" {
		t.Fatalf("newest first, one row per pod: %+v", got)
	}
	if got[0].StartedAt.Location() != time.UTC {
		t.Fatal("started_at must be UTC")
	}
	for _, v := range got[0].Vars {
		switch v.Name {
		case "RIVOLT_SITE":
			if v.Value == nil || *v.Value != "lab" {
				t.Fatalf("RIVOLT_SITE must be shown: %+v", v)
			}
		case "RIVOLT_KEK":
			if v.Value != nil {
				t.Fatal("RIVOLT_KEK must be stored without its value")
			}
		}
	}
}
