package monitor

import (
	"math"
	"testing"
	"time"
)

var cfg = Config{Threshold: 0.20, Hysteresis: 2, Cooldown: 10 * time.Second, MinShare: 0.01, MinSamples: 5}

var t0 = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

func at(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }

// balanced: assigned ratios match throughput exactly (100:50:25 → 4/7, 2/7, 1/7).
func balanced() []Input {
	return []Input{
		{ID: 1, Assigned: 4.0 / 7, Throughput: 400, Samples: 10},
		{ID: 2, Assigned: 2.0 / 7, Throughput: 200, Samples: 10},
		{ID: 3, Assigned: 1.0 / 7, Throughput: 100, Samples: 10},
	}
}

// slowed: worker 2 runs 3× slower than its assignment assumes.
func slowed() []Input {
	in := balanced()
	in[1].Throughput = 200.0 / 3
	return in
}

func TestNoDriftNoReshard(t *testing.T) {
	m := New(cfg)
	for s := 0; s < 60; s += 5 {
		if d := m.Check(at(s), balanced()); d.Reshard || d.MaxDrift > 1e-9 {
			t.Fatalf("t=%ds: reshard=%v drift=%v", s, d.Reshard, d.MaxDrift)
		}
	}
}

func TestRelativeDrift(t *testing.T) {
	d := New(cfg).Check(at(0), slowed())
	// Worker 2: actual = 66.7 / 566.7 = 0.1176, expected 0.2857 → drift ≈ 0.588.
	if got := d.Drift[2]; math.Abs(got-0.5882) > 1e-3 {
		t.Fatalf("drift[2] = %v, want ≈ 0.588", got)
	}
	// A tiny worker is not hidden by an absolute threshold: 9 % → 6 % is 33 % relative drift.
	small := []Input{
		{ID: 1, Assigned: 0.91, Throughput: 94, Samples: 10},
		{ID: 2, Assigned: 0.09, Throughput: 6, Samples: 10},
	}
	if got := New(cfg).Check(at(0), small).Drift[2]; got < 0.30 {
		t.Fatalf("small worker drift = %v, want ≥ 0.30", got)
	}
}

func TestHysteresisRequiresConsecutiveChecks(t *testing.T) {
	m := New(cfg)
	if d := m.Check(at(0), slowed()); d.Reshard {
		t.Fatal("re-shard on the first drifting check; hysteresis needs 2")
	}
	// A clean check in between resets the streak.
	m.Check(at(5), balanced())
	if d := m.Check(at(10), slowed()); d.Reshard {
		t.Fatal("streak should have been reset by the clean check")
	}
	if d := m.Check(at(15), slowed()); !d.Reshard {
		t.Fatal("expected a re-shard after 2 consecutive drifting checks")
	}
}

func TestReshardRatiosFollowThroughput(t *testing.T) {
	m := New(cfg)
	m.Check(at(0), slowed())
	d := m.Check(at(5), slowed())
	if !d.Reshard {
		t.Fatal("expected a re-shard")
	}
	total := 400 + 200.0/3 + 100
	want := map[uint32]float64{1: 400 / total, 2: (200.0 / 3) / total, 3: 100 / total}
	var sum float64
	for id, r := range d.NewRatios {
		sum += r
		if math.Abs(r-want[id]) > 1e-9 {
			t.Errorf("ratio[%d] = %v, want %v", id, r, want[id])
		}
	}
	if math.Abs(sum-1) > 1e-9 {
		t.Errorf("ratios sum to %v", sum)
	}
}

func TestCooldown(t *testing.T) {
	m := New(cfg)
	m.Check(at(0), slowed())
	if !m.Check(at(5), slowed()).Reshard {
		t.Fatal("expected the first re-shard")
	}
	// Drift persists (the caller has not applied the new ratios), but the
	// cooldown blocks another re-shard until 10 s have passed.
	m.Check(at(7), slowed())
	if m.Check(at(9), slowed()).Reshard {
		t.Fatal("re-shard inside the cooldown")
	}
	if !m.Check(at(15), slowed()).Reshard {
		t.Fatal("expected a re-shard once the cooldown expired")
	}
}

func TestUnmeasuredWorkersAreSkippedAndKeepTheirRatio(t *testing.T) {
	in := append(slowed(), Input{ID: 4, Assigned: 0.2, Throughput: 0, Samples: 0})
	// Renormalize the others so the four ratios sum to 1.
	for i := range 3 {
		in[i].Assigned *= 0.8
	}
	m := New(cfg)
	m.Check(at(0), in)
	d := m.Check(at(5), in)
	if !d.Reshard {
		t.Fatal("expected a re-shard")
	}
	if _, ok := d.Drift[4]; ok {
		t.Fatal("an unmeasured worker must not get a drift value")
	}
	if math.Abs(d.NewRatios[4]-0.2) > 1e-9 {
		t.Fatalf("unmeasured worker ratio = %v, want 0.2 kept", d.NewRatios[4])
	}
}

func TestSingleMeasuredWorkerNeverDrifts(t *testing.T) {
	m := New(cfg)
	in := []Input{{ID: 1, Assigned: 1, Throughput: 10, Samples: 10}, {ID: 2, Assigned: 0, Throughput: 0, Samples: 0}}
	for s := 0; s < 30; s += 5 {
		if m.Check(at(s), in).Reshard {
			t.Fatal("re-shard with a single measured worker")
		}
	}
}

func TestResetStreak(t *testing.T) {
	m := New(cfg)
	m.Check(at(0), slowed())
	m.ResetStreak() // membership changed
	if m.Check(at(5), slowed()).Reshard {
		t.Fatal("streak should restart after a membership change")
	}
}

func TestApplyFloor(t *testing.T) {
	got := ApplyFloor(map[uint32]float64{1: 0.995, 2: 0.005}, 0.01)
	if got[2] < 0.0099 || math.Abs(got[1]+got[2]-1) > 1e-9 {
		t.Fatalf("ApplyFloor = %v", got)
	}
	got = ApplyFloor(map[uint32]float64{1: 0, 2: 0}, 0)
	if got[1] != 0.5 || got[2] != 0.5 {
		t.Fatalf("all-zero ratios should split equally, got %v", got)
	}
}
