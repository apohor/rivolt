package rivian

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// A device time on a frame is trusted only when it is plausible: not before frameTimeFloor and not more than frameTimeMaxAhead past the
// moment the frame arrived. A replay legitimately carries an old time (a power state from days ago), so an old time inside the window
// is fine; what this catches is a unit mix-up (seconds read as milliseconds is a January 1970 time, milliseconds read as seconds is
// tens of thousands of years ahead). An implausible time is treated as unknown (zero) and counted.
var frameTimeFloor = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

const frameTimeMaxAhead = 24 * time.Hour

// badFrameTime reports whether a positive device time in milliseconds is implausible at now.
func badFrameTime(tsMs int64, now time.Time) bool {
	if tsMs <= 0 {
		return false // unknown, not wrong
	}
	if tsMs > 1<<50 { // beyond time.UnixMilli's sane range
		return true
	}
	t := time.UnixMilli(tsMs)
	return t.Before(frameTimeFloor) || t.After(now.Add(frameTimeMaxAhead))
}

var badTimestampObserver atomic.Pointer[func(topic, model string)]

// SetBadTimestampObserver installs the rivolt_rivian_bad_timestamp_total{topic,model} hook (main, once, at boot; nil removes it).
func SetBadTimestampObserver(fn func(topic, model string)) {
	if fn == nil {
		badTimestampObserver.Store(nil)
		return
	}
	badTimestampObserver.Store(&fn)
}

// timestampTopic bounds the topic label to the topics we decode.
func timestampTopic(rvm string) string {
	if strings.HasPrefix(rvm, "dynamics.") || strings.HasPrefix(rvm, "vehicle.") {
		return rvm
	}
	return "other"
}

// noteBadTimestamp counts an implausible device time and warns once a minute per vehicle and topic (vehicle prefix only).
func (m *StateMonitor) noteBadTimestamp(vehicleID, rvm string, tsMs int64) {
	topic := timestampTopic(rvm)
	model := "unknown"
	m.mu.Lock()
	if v := m.vehicleInfo[vehicleID]; v != nil && v.Model != "" {
		model = strings.ToLower(v.Model)
	}
	if m.badTsAt == nil {
		m.badTsAt = make(map[string]time.Time)
	}
	key := vehicleID + "|" + topic
	now := m.clock()
	warn := now.Sub(m.badTsAt[key]) >= time.Minute
	if warn {
		m.badTsAt[key] = now
	}
	m.mu.Unlock()
	if fn := badTimestampObserver.Load(); fn != nil {
		(*fn)(topic, model)
	}
	if warn {
		m.logger.Warn("frame time implausible, treated as unknown", "vehicle", shortVehicle(vehicleID), "topic", topic, "model", model,
			"ts", fmt.Sprint(tsMs))
	}
}
