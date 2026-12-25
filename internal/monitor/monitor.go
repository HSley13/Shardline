// Package monitor decides when measured throughput has drifted far enough
// from the assigned shard ratios to justify a re-shard (README §4.3).
//
// It is pure logic: the caller passes in the time and the measurements, which
// keeps every rule testable with a fake clock.
package monitor

import (
	"math"
	"time"
)

type Config struct {
	Threshold  float64       // relative drift that counts as drifting
	Hysteresis int           // consecutive drifting checks required
	Cooldown   time.Duration // minimum time between drift re-shards
	MinShare   float64       // starvation floor applied to new ratios
	MinSamples int           // samples a worker needs before its throughput counts
}

// Input describes one live worker at check time.
type Input struct {
	ID         uint32
	Assigned   float64 // current shard ratio
	Throughput float64 // sliding-window mean, items/s
	Samples    int     // samples in the window
}

type Decision struct {
	Reshard   bool
	MaxDrift  float64
	Drift     map[uint32]float64 // relative drift per measured worker
	Actual    map[uint32]float64 // share of measured throughput per measured worker
	NewRatios map[uint32]float64 // set when Reshard is true; covers every input worker
}

type Monitor struct {
	cfg         Config
	streak      int
	lastReshard time.Time
}

func New(cfg Config) *Monitor { return &Monitor{cfg: cfg} }

// ResetStreak forgets consecutive drifting checks; called when membership
// changes, because the plan they measured no longer exists.
func (m *Monitor) ResetStreak() { m.streak = 0 }

// Check compares measured and assigned shares and decides whether to re-shard.
//
// Only workers with at least MinSamples samples are compared. Their assigned
// ratios are renormalized among themselves, so an unmeasured newcomer does not
// distort everyone else's drift. When a re-shard fires, measured workers get
// their measured share of the ratio mass they held; unmeasured workers keep
// their ratio; then the floor is applied and everything is renormalized.
func (m *Monitor) Check(now time.Time, in []Input) Decision {
	d := Decision{Drift: map[uint32]float64{}, Actual: map[uint32]float64{}}
	var measured []Input
	var sumT, sumA float64
	for _, w := range in {
		if w.Samples >= m.cfg.MinSamples && w.Throughput > 0 {
			measured = append(measured, w)
			sumT += w.Throughput
			sumA += w.Assigned
		}
	}
	if len(measured) < 2 || sumA <= 0 {
		// One worker always holds 100 % of what is measured: nothing to compare.
		m.streak = 0
		return d
	}
	for _, w := range measured {
		actual := w.Throughput / sumT
		expected := w.Assigned / sumA
		drift := math.Inf(1)
		if expected > 0 {
			drift = math.Abs(actual-expected) / expected
		}
		d.Actual[w.ID], d.Drift[w.ID] = actual, drift
		d.MaxDrift = max(d.MaxDrift, drift)
	}

	if d.MaxDrift <= m.cfg.Threshold {
		m.streak = 0
		return d
	}
	m.streak++
	if m.streak < m.cfg.Hysteresis || (!m.lastReshard.IsZero() && now.Sub(m.lastReshard) < m.cfg.Cooldown) {
		return d
	}

	ratios := make(map[uint32]float64, len(in))
	for _, w := range in {
		if a, ok := d.Actual[w.ID]; ok {
			ratios[w.ID] = a * sumA
		} else {
			ratios[w.ID] = w.Assigned
		}
	}
	d.Reshard = true
	d.NewRatios = ApplyFloor(ratios, m.cfg.MinShare)
	m.streak = 0
	m.lastReshard = now
	return d
}

// ApplyFloor raises every ratio to at least minShare and renormalizes to 1.
func ApplyFloor(ratios map[uint32]float64, minShare float64) map[uint32]float64 {
	out := make(map[uint32]float64, len(ratios))
	var sum float64
	for id, r := range ratios {
		r = max(r, minShare)
		out[id] = r
		sum += r
	}
	for id := range out {
		if sum > 0 {
			out[id] /= sum
		} else {
			out[id] = 1 / float64(len(out))
		}
	}
	return out
}
