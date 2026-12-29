package config

import (
	"io"
	"testing"
	"time"
)

func TestCoordinatorDefaults(t *testing.T) {
	c, err := ParseCoordinator(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.Heartbeat != 2*time.Second || c.SuspectAfter != 3 || c.DeadAfter != 5 {
		t.Errorf("heartbeat defaults: %v %d %d", c.Heartbeat, c.SuspectAfter, c.DeadAfter)
	}
	if !c.Adaptive || !c.WorkStealing || c.DriftThreshold != 0.20 || c.CheckInterval != 5*time.Second ||
		c.Hysteresis != 2 || c.Window != 10 || c.Cooldown != 10*time.Second || c.MinShare != 0.01 {
		t.Errorf("adaptive defaults: %+v", c)
	}
}

func TestEnvironmentFallback(t *testing.T) {
	t.Setenv("DRIFT_THRESHOLD", "0.35")
	t.Setenv("ADAPTIVE", "false")
	t.Setenv("WORK_STEALING", "false")
	c, err := ParseCoordinator(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.DriftThreshold != 0.35 || c.Adaptive || c.WorkStealing {
		t.Errorf("env not applied: drift=%v adaptive=%v", c.DriftThreshold, c.Adaptive)
	}
}

func TestFlagWinsOverEnvironment(t *testing.T) {
	t.Setenv("SPEED_SCORE", "10")
	w, err := ParseWorker([]string{"--speed", "60"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if w.Speed != 60 {
		t.Errorf("speed = %v, want 60", w.Speed)
	}
}

func TestWorkerSpeedAuto(t *testing.T) {
	w, err := ParseWorker([]string{"--speed", "auto"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if w.Speed != 0 {
		t.Errorf("auto speed should be 0 (measure later), got %v", w.Speed)
	}
}

func TestInvalidValuesRejected(t *testing.T) {
	cases := []struct {
		name string
		err  func() error
	}{
		{"speed zero", func() error { _, err := ParseWorker([]string{"--speed", "0"}, io.Discard); return err }},
		{"speed text", func() error { _, err := ParseWorker([]string{"--speed", "fast"}, io.Discard); return err }},
		{"dead before suspect", func() error {
			_, err := ParseCoordinator([]string{"--suspect-after", "5", "--dead-after", "3"}, io.Discard)
			return err
		}},
		{"min-share one", func() error { _, err := ParseCoordinator([]string{"--min-share", "1"}, io.Discard); return err }},
		{"verify typo", func() error { _, err := ParseClient([]string{"--verify", "some"}, io.Discard); return err }},
	}
	for _, tc := range cases {
		if tc.err() == nil {
			t.Errorf("%s: expected an error", tc.name)
		}
	}
}

func TestParseLocal(t *testing.T) {
	l, err := ParseLocal([]string{"--workers", "a:100, b:auto"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Workers) != 2 || l.Workers[1] != (WorkerSpec{"b", "auto"}) {
		t.Fatalf("workers = %+v", l.Workers)
	}
	for _, bad := range []string{"a", "a:0", "a:1,a:2", "a:fast"} {
		if _, err := ParseLocal([]string{"--workers", bad}, io.Discard); err == nil {
			t.Errorf("--workers %q: expected an error", bad)
		}
	}
}
