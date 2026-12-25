package detector

import (
	"testing"
	"time"

	"github.com/HSley13/shardline/internal/pb"
)

var cfg = Config{Heartbeat: 2 * time.Second, SuspectAfter: 3, DeadAfter: 5}

var t0 = time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)

func sec(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }

func TestHangThresholds(t *testing.T) {
	st := Status{LastSeen: t0}
	cases := []struct {
		at   float64
		want pb.WorkerState
	}{
		{0, pb.WorkerState_ALIVE},
		{5.9, pb.WorkerState_ALIVE},
		{6, pb.WorkerState_SUSPECTED}, // 3 missed heartbeats
		{9.9, pb.WorkerState_SUSPECTED},
		{10, pb.WorkerState_DEAD}, // 5 missed heartbeats
	}
	for _, c := range cases {
		if got := cfg.Evaluate(sec(c.at), st); got != c.want {
			t.Errorf("silent for %.1fs: %v, want %v", c.at, got, c.want)
		}
	}
}

func TestHeartbeatRecoversSuspectedWorker(t *testing.T) {
	st := Status{LastSeen: t0}
	if cfg.Evaluate(sec(7), st) != pb.WorkerState_SUSPECTED {
		t.Fatal("expected SUSPECTED after 7 s of silence")
	}
	st.LastSeen = sec(7.5)
	if got := cfg.Evaluate(sec(8), st); got != pb.WorkerState_ALIVE {
		t.Fatalf("after a heartbeat: %v, want ALIVE", got)
	}
}

func TestCrashIsSuspectedAtOnceThenDead(t *testing.T) {
	st := Status{LastSeen: sec(100), Disconnected: true, DisconnectedAt: sec(100)}
	if got := cfg.Evaluate(sec(100), st); got != pb.WorkerState_SUSPECTED {
		t.Fatalf("right after the stream broke: %v, want SUSPECTED", got)
	}
	if got := cfg.Evaluate(sec(109.9), st); got != pb.WorkerState_SUSPECTED {
		t.Fatalf("9.9 s later: %v, want SUSPECTED", got)
	}
	if got := cfg.Evaluate(sec(110), st); got != pb.WorkerState_DEAD {
		t.Fatalf("10 s later: %v, want DEAD", got)
	}
}
