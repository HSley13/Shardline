package worker

import (
	"context"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/pb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestCrashRestartDelay(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cfg := config.Worker{Name: "w", Speed: 100, Threads: 1, CrashRestartDelay: 300 * time.Millisecond}

	// The crash records its time; the "restarted" process then waits out the rest of the delay.
	crashed := New(cfg, quiet)
	crashed.SetExit(func(int) {})
	crashed.control(&pb.WorkerControl{Action: pb.WorkerControl_CRASH})

	start := time.Now()
	if !New(cfg, quiet).waitAfterCrash(context.Background()) {
		t.Fatal("waitAfterCrash returned false")
	}
	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Fatalf("waited %v, want about 300ms", waited)
	}
	// The marker is consumed: a later normal start does not wait.
	start = time.Now()
	New(cfg, quiet).waitAfterCrash(context.Background())
	if time.Since(start) > 50*time.Millisecond {
		t.Fatal("a second start should not wait")
	}
}

func TestNoDelayConfiguredMeansNoMarker(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	w := New(config.Worker{Name: "w", Speed: 100, Threads: 1}, quiet)
	w.SetExit(func(int) {})
	w.control(&pb.WorkerControl{Action: pb.WorkerControl_CRASH})
	if _, err := os.Stat(w.crashMarker()); err == nil {
		t.Fatal("no marker should be written when the delay is off")
	}
}

func TestSlowFastAndHeal(t *testing.T) {
	w := New(config.Worker{Name: "w", Speed: 25, Threads: 1}, quiet)
	steps := []struct {
		ctl  *pb.WorkerControl
		want float64
	}{
		{&pb.WorkerControl{Action: pb.WorkerControl_SLOW, Factor: 3}, 3},
		{&pb.WorkerControl{Action: pb.WorkerControl_FAST, Factor: 2}, 0.5},
		{&pb.WorkerControl{Action: pb.WorkerControl_FAST, Factor: 0.5}, 0.5}, // invalid factors are ignored
		{&pb.WorkerControl{Action: pb.WorkerControl_HEAL}, 1},
	}
	for _, s := range steps {
		w.control(s.ctl)
		if got := w.slowFactor(); got != s.want {
			t.Fatalf("after %v %v: work multiplier %v, want %v", s.ctl.Action, s.ctl.Factor, got, s.want)
		}
	}
}
