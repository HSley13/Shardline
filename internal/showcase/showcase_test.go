package showcase

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

// fakeCluster reacts to faults the way the real coordinator would, at once.
type fakeCluster struct {
	mu       sync.Mutex
	workers  []*pb.WorkerInfo
	events   []eventlog.Event
	adaptive bool
	resets   int
	actions  []string
	stealing bool
	steals   []bool // every SetStealing, in order
}

func newFake(n int) *fakeCluster {
	f := &fakeCluster{stealing: true}
	for i, name := range []string{"fast", "medium", "slow", "tiny"}[:n] {
		f.workers = append(f.workers, &pb.WorkerInfo{Name: name, State: pb.WorkerState_ALIVE, SpeedScore: float64(100 - 25*i), AssignedRatio: 1 / float64(n)})
	}
	return f
}

func (f *fakeCluster) emit(typ, worker, details string) {
	f.events = append(f.events, eventlog.Event{UnixMs: time.Now().UnixMilli(), Type: typ, Worker: worker, Details: details})
}

func (f *fakeCluster) State() *pb.ClusterState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &pb.ClusterState{Workers: f.workers, Adaptive: f.adaptive, WorkStealing: f.stealing}
}

func (f *fakeCluster) Events(int) []eventlog.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]eventlog.Event(nil), f.events...)
}

func (f *fakeCluster) Jobs(int) []eventlog.Job {
	now := time.Now().UnixMilli()
	var jobs []eventlog.Job
	for t := now - 60_000; t <= now; t += 5 {
		jobs = append(jobs, eventlog.Job{UnixMs: t, LatencyMs: 100, OK: true})
	}
	return jobs
}

func (f *fakeCluster) ControlWorker(name string, ctl *pb.WorkerControl) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.actions = append(f.actions, ctl.Action.String()+" "+name)
	switch ctl.Action {
	case pb.WorkerControl_SLOW:
		f.emit(eventlog.Reshard, "", "reason=DRIFT")
	case pb.WorkerControl_CRASH:
		f.emit(eventlog.Reassign, name, "")
		f.emit(eventlog.Suspected, name, "connection lost")
		f.emit(eventlog.Dead, name, "did not reconnect")
		f.emit(eventlog.WorkerJoined, name, "")
	case pb.WorkerControl_FREEZE:
		f.emit(eventlog.Suspected, name, "missed heartbeats")
		f.emit(eventlog.Dead, name, "missed heartbeats")
	case pb.WorkerControl_HEAL:
		f.emit(eventlog.Recovered, name, "heartbeats resumed")
		f.emit(eventlog.Reshard, "", "reason=DRIFT")
	}
	return nil
}

func (f *fakeCluster) SetAdaptive(on bool) { f.mu.Lock(); f.adaptive = on; f.mu.Unlock() }
func (f *fakeCluster) SetStealing(on bool) {
	f.mu.Lock()
	f.stealing = on
	f.steals = append(f.steals, on)
	f.mu.Unlock()
}
func (f *fakeCluster) Reset()                  { f.mu.Lock(); f.resets++; f.mu.Unlock() }
func (f *fakeCluster) Announce(string, string) {}

func waitIdle(t *testing.T, r *Runner) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for r.Status().Running {
		if time.Now().After(deadline) {
			t.Fatal("scenario did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func keys(res *Result) map[string]bool {
	m := map[string]bool{}
	for _, mt := range res.Metrics {
		m[mt.Key] = true
	}
	return m
}

func TestEveryScenarioCompletesWithItsMetrics(t *testing.T) {
	want := map[string][]string{
		"tour":    {"time_to_reshard", "detect_crash", "time_to_rejoin", "detect_hang", "time_to_recover", "failed_jobs"},
		"adapt":   {"lat_baseline", "time_to_reshard", "share_before", "share_after", "lat_after_reshard", "time_to_restore_share", "lat_healed"},
		"crash":   {"detect_crash", "time_to_dead", "time_to_rejoin", "reassigned_chunks", "failed_jobs"},
		"hang":    {"detect_hang", "time_to_dead", "time_to_recover"},
		"compare": {"lat_baseline", "lat_static", "lat_adaptive", "improvement", "lat_stealing", "improvement_stealing", "lat_adaptive_first", "lat_stealing_first", "lat_ideal"},
	}
	for _, info := range New(newFake(4)).Catalog() {
		f := newFake(4)
		r := New(f)
		r.scale = 0.001
		if err := r.Start(info.Name); err != nil {
			t.Fatalf("%s: %v", info.Name, err)
		}
		waitIdle(t, r)
		res := r.Last()
		if res == nil || !res.Completed {
			t.Fatalf("%s: result %+v", info.Name, res)
		}
		got := keys(res)
		for _, k := range want[info.Name] {
			if !got[k] {
				t.Errorf("%s: missing metric %q (got %v)", info.Name, k, res.Metrics)
			}
		}
	}
}

func TestScenarioTargetsByDeclaredSpeed(t *testing.T) {
	f := newFake(4)
	r := New(f)
	r.scale = 0.001
	r.Start("crash")
	waitIdle(t, r)
	if f.actions[0] != "CRASH slow" { // third fastest
		t.Fatalf("crash targeted %q, want the third-fastest worker", f.actions[0])
	}
}

func TestCompareRestoresModeWithReset(t *testing.T) {
	f := newFake(3)
	r := New(f)
	r.scale = 0.001
	r.Start("compare")
	waitIdle(t, r)
	if f.resets < 3 {
		t.Fatalf("compare should reset before each phase and at the end, got %d resets", f.resets)
	}
}

func TestStartErrors(t *testing.T) {
	if err := New(newFake(2)).Start("tour"); !errors.Is(err, ErrFewWorkers) {
		t.Fatalf("2 workers: %v, want ErrFewWorkers", err)
	}
	r := New(newFake(3))
	if err := r.Start("nope"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}
	if err := r.Start("tour"); err != nil {
		t.Fatal(err)
	}
	if err := r.Start("crash"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second start: %v, want ErrBusy", err)
	}
	r.Stop()
}

func TestStopCleansUp(t *testing.T) {
	f := newFake(4)
	r := New(f)
	if err := r.Start("tour"); err != nil {
		t.Fatal(err)
	}
	// The scenario goroutine sets its first narration step right after Start.
	deadline := time.Now().Add(2 * time.Second)
	for r.Status().Step == "" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if st := r.Status(); !st.Running || st.Scenario != "tour" || st.Step != "intro" {
		t.Fatalf("status = %+v", st)
	}
	r.Stop()
	res := r.Last()
	if res == nil || res.Completed || res.Error != "stopped" {
		t.Fatalf("result after stop = %+v", res)
	}
	if f.resets != 1 || r.Status().Running {
		t.Fatalf("stop should reset the cluster once and end the run (resets=%d)", f.resets)
	}
}

func TestRankingPrefersMeasuredThroughput(t *testing.T) {
	st := &pb.ClusterState{Workers: []*pb.WorkerInfo{
		{Name: "pi-fast", State: pb.WorkerState_ALIVE, SpeedScore: 100, ItemsPerS: 850},
		{Name: "laptop", State: pb.WorkerState_ALIVE, SpeedScore: 98, ItemsPerS: 1700},
		{Name: "pi-tiny", State: pb.WorkerState_ALIVE, SpeedScore: 10, ItemsPerS: 85},
		{Name: "gone", State: pb.WorkerState_DEAD, SpeedScore: 500},
	}}
	if got := aliveBySpeed(st); !slices.Equal(got, []string{"laptop", "pi-fast", "pi-tiny"}) {
		t.Fatalf("measured ranking: %v", got)
	}
	// Until every alive worker is measured, declared speeds decide.
	st.Workers[2].ItemsPerS = 0
	if got := aliveBySpeed(st); !slices.Equal(got, []string{"pi-fast", "laptop", "pi-tiny"}) {
		t.Fatalf("declared ranking: %v", got)
	}
}

func TestStealingIsIsolatedPerScenario(t *testing.T) {
	// The slowdown scenario measures re-balancing alone: stealing is off while
	// it runs and back on after.
	f := newFake(4)
	r := New(f)
	r.scale = 0.001
	if err := r.Start("adapt"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r)
	if !slices.Equal(f.steals, []bool{false, true}) || !f.stealing {
		t.Fatalf("adapt: stealing switched %v, now %v; want off then back on", f.steals, f.stealing)
	}
	// The comparison runs static, adaptive, then adaptive with stealing.
	f = newFake(4)
	r = New(f)
	r.scale = 0.001
	if err := r.Start("compare"); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, r)
	if !slices.Equal(f.steals, []bool{false, false, true}) {
		t.Fatalf("compare: stealing per phase %v, want [false false true]", f.steals)
	}
}
