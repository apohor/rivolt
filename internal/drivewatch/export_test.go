package drivewatch

import (
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func newExporter() *Exporter {
	return &Exporter{
		Miles: prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "m"}, []string{"vehicle", "kind"}),
		Moved: prometheus.NewGauge(prometheus.GaugeOpts{Name: "moved"}),
	}
}

func TestExporterShowsOnlyVehiclesWithMilesAndDropsThemAfter(t *testing.T) {
	e := newExporter()
	e.Report(Summary{Moved: 40, Vehicles: []Vehicle{
		{ID: "aaaa0001-0000-4000-8000-000000000001", Moved: 12, Unrecorded: 11, Blind: 12},
		{ID: "bbbb0002-0000-4000-8000-000000000002", Moved: 5, Blind: 5},
	}})
	if got := testutil.ToFloat64(e.Miles.WithLabelValues("aaaa0001", KindUnrecorded)); got != 11 {
		t.Errorf("unrecorded = %v, want 11", got)
	}
	if got := testutil.ToFloat64(e.Miles.WithLabelValues("bbbb0002", KindBlind)); got != 5 {
		t.Errorf("blind = %v, want 5", got)
	}
	if got := testutil.ToFloat64(e.Moved); got != 40 {
		t.Errorf("moved = %v, want 40", got)
	}
	if n := testutil.CollectAndCount(e.Miles); n != 4 {
		t.Errorf("series = %d, want 4 (two vehicles, two kinds)", n)
	}

	// Next round: the first vehicle still has miles, the second has none: its series go, the first's stay.
	e.Report(Summary{Moved: 3, Vehicles: []Vehicle{{ID: "aaaa0001-0000-4000-8000-000000000001", Unrecorded: 2, Blind: 2}}})
	if n := testutil.CollectAndCount(e.Miles); n != 2 {
		t.Errorf("series after = %d, want 2", n)
	}
	e.Report(Summary{})
	if n := testutil.CollectAndCount(e.Miles); n != 0 {
		t.Errorf("series when all clear = %d, want 0", n)
	}
	if got := testutil.ToFloat64(e.Moved); got != 0 {
		t.Errorf("moved when nobody drove = %v, want 0", got)
	}
}

func TestExporterCapsTheVehicles(t *testing.T) {
	e := newExporter()
	var vs []Vehicle
	for i := 0; i < MaxVehicles+5; i++ {
		vs = append(vs, Vehicle{ID: fmt.Sprintf("%08x-rest", i), Unrecorded: float64(100 - i)})
	}
	e.Report(Summary{Vehicles: vs})
	if n := testutil.CollectAndCount(e.Miles); n != 2*MaxVehicles {
		t.Errorf("series = %d, want %d", n, 2*MaxVehicles)
	}
}

func TestLabelIsTheUUIDPrefix(t *testing.T) {
	if got := Label("cccc0003-1111-4222-8333-444455556666"); got != "cccc0003" {
		t.Errorf("Label = %q", got)
	}
	if got := Label("short"); got != "short" {
		t.Errorf("Label(short) = %q", got)
	}
}
