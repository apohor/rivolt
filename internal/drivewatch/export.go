package drivewatch

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// Kinds are the values of the kind label on the per-vehicle gauge.
const (
	KindUnrecorded = "unrecorded"
	KindBlind      = "blind"
)

// Exporter turns each Summary into gauges: Miles{vehicle, kind} for the vehicles with any unrecorded or blind miles (at most MaxVehicles,
// and only while they have some), Moved for the fleet. A vehicle's series is deleted once it has nothing left to show, and only after the
// new values are set, so a scrape never sees a vehicle that still has miles drop out between two measurements.
type Exporter struct {
	Miles *prometheus.GaugeVec // labels: vehicle, kind
	Moved prometheus.Gauge

	mu    sync.Mutex
	shown map[string]bool // vehicle labels exported last time
}

// Report exports s.
func (e *Exporter) Report(s Summary) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.shown == nil {
		e.shown = map[string]bool{}
	}
	e.Moved.Set(s.Moved)
	now := map[string]bool{}
	for i, v := range s.Vehicles {
		if i >= MaxVehicles {
			break
		}
		l := Label(v.ID)
		now[l] = true
		e.Miles.WithLabelValues(l, KindUnrecorded).Set(v.Unrecorded)
		e.Miles.WithLabelValues(l, KindBlind).Set(v.Blind)
	}
	for l := range e.shown {
		if !now[l] {
			e.Miles.DeleteLabelValues(l, KindUnrecorded)
			e.Miles.DeleteLabelValues(l, KindBlind)
		}
	}
	e.shown = now
}
