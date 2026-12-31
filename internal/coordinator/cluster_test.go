package coordinator_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/client"
	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/coordinator"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/worker"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type cluster struct {
	t    *testing.T
	ctx  context.Context
	c    *coordinator.Coordinator
	addr string
}

func newCluster(t *testing.T, mutate func(*config.Coordinator)) *cluster {
	t.Helper()
	cfg, err := config.ParseCoordinator(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ResultsDir = t.TempDir()
	cfg.UsersFile = filepath.Join(t.TempDir(), "users.json")
	if mutate != nil {
		mutate(&cfg)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c, err := coordinator.New(cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan struct{})
	go func() { c.Serve(ctx, lis, nil); close(served) }()
	t.Cleanup(func() { cancel(); <-served })
	return &cluster{t: t, ctx: ctx, c: c, addr: lis.Addr().String()}
}

// fast shrinks every interval so failure and drift scenarios run in seconds:
// SUSPECTED after 300 ms of silence, DEAD after 500 ms, drift checks every 200 ms.
func fast(adaptive bool) func(*config.Coordinator) {
	return func(c *config.Coordinator) {
		c.Heartbeat = 100 * time.Millisecond
		c.SuspectAfter, c.DeadAfter = 3, 5
		c.CheckInterval = 200 * time.Millisecond
		c.Hysteresis = 2
		c.Window = 6
		c.Cooldown = 400 * time.Millisecond
		c.Adaptive = adaptive
	}
}

type testWorker struct {
	*worker.Worker
	stop context.CancelFunc // graceful shutdown
	errc chan error
}

func (cl *cluster) addWorker(name string, speed float64, token string) *testWorker {
	ctx, cancel := context.WithCancel(cl.ctx)
	w := worker.New(config.Worker{CoordinatorAddr: cl.addr, Name: name, Speed: speed, Threads: 1, JoinToken: token}, quiet)
	tw := &testWorker{Worker: w, stop: cancel, errc: make(chan error, 1)}
	go func() { tw.errc <- w.Run(ctx) }()
	cl.t.Cleanup(w.Abort)
	return tw
}

func (cl *cluster) waitFor(what string, timeout time.Duration, cond func(*pb.ClusterState) bool) *pb.ClusterState {
	cl.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		st := cl.c.State()
		if cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			cl.t.Fatalf("timed out waiting for %s; state: %v", what, st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (cl *cluster) control(name string, action pb.WorkerControl_Action, factor float64) {
	cl.t.Helper()
	if err := cl.c.ControlWorker(name, &pb.WorkerControl{Action: action, Factor: factor}); err != nil {
		cl.t.Fatal(err)
	}
}

// run submits jobs forever in the background until the test ends.
func (cl *cluster) run(items int) {
	ctx, cancel := context.WithCancel(cl.ctx)
	done := make(chan struct{})
	go func() {
		client.Run(ctx, config.Client{CoordinatorAddr: cl.addr, Items: items, Verify: "sample", ResultsDir: cl.t.TempDir()}, quiet)
		close(done)
	}()
	cl.t.Cleanup(func() { cancel(); <-done })
}

func (cl *cluster) hasEvent(typ, worker, detail string) bool {
	for _, e := range cl.c.Events(1000) {
		if e.Type == typ && (worker == "" || e.Worker == worker) && strings.Contains(e.Details, detail) {
			return true
		}
	}
	return false
}

func alive(n int) func(*pb.ClusterState) bool {
	return func(st *pb.ClusterState) bool {
		k := 0
		for _, w := range st.Workers {
			if w.State == pb.WorkerState_ALIVE {
				k++
			}
		}
		return k == n
	}
}

func find(st *pb.ClusterState, name string) *pb.WorkerInfo {
	for _, w := range st.Workers {
		if w.Name == name {
			return w
		}
	}
	return nil
}

func inState(name string, s pb.WorkerState) func(*pb.ClusterState) bool {
	return func(st *pb.ClusterState) bool { w := find(st, name); return w != nil && w.State == s }
}

func TestClusterBasic(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("fast", 100, "")
	cl.addWorker("medium", 50, "")
	cl.addWorker("slow", 25, "")
	st := cl.waitFor("3 workers", 10*time.Second, alive(3))

	// Plan from declared speeds before anything is measured: 100:50:25.
	want := map[string]float64{"fast": 4.0 / 7, "medium": 2.0 / 7, "slow": 1.0 / 7}
	for _, w := range st.Workers {
		if math.Abs(w.AssignedRatio-want[w.Name]) > 1e-9 {
			t.Errorf("%s assigned %.4f, want %.4f", w.Name, w.AssignedRatio, want[w.Name])
		}
	}

	err := client.Run(cl.ctx, config.Client{
		CoordinatorAddr: cl.addr,
		Jobs:            20,
		Items:           35,
		Verify:          "sample", // every item is checked in TestJobResultMatchesLocalComputation
		ResultsDir:      t.TempDir(),
	}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if got := cl.c.State().JobsCompleted; got != 20 {
		t.Fatalf("jobs completed = %d, want 20", got)
	}
}

func TestSubmitWithoutWorkersIsUnavailable(t *testing.T) {
	cl := newCluster(t, nil)
	_, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 1, NumItems: 10})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err = %v, want Unavailable", err)
	}
}

func TestJobResultMatchesLocalComputation(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.waitFor("2 workers", 10*time.Second, alive(2))
	res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 123, NumItems: 9})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Verify(res.Checksums, 123, 9, "all", nil); err != nil {
		t.Fatal(err)
	}
	if len(res.Timings) != 2 {
		t.Fatalf("got %d chunk timings, want 2", len(res.Timings))
	}
	if res.Accuracy < 0.8 || res.Accuracy > 1 {
		t.Fatalf("accuracy %v; the digit model should classify most images correctly", res.Accuracy)
	}
}

func TestGracefulLeaveAndRejoin(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("a", 100, "")
	b := cl.addWorker("b", 100, "")
	st := cl.waitFor("2 workers", 10*time.Second, alive(2))
	epoch := st.PlanEpoch

	b.stop()
	st = cl.waitFor("b to leave", 10*time.Second, inState("b", pb.WorkerState_DEAD))
	if find(st, "a").AssignedRatio != 1 || st.PlanEpoch <= epoch {
		t.Fatalf("after leave: a ratio %v, epoch %d (was %d)", find(st, "a").AssignedRatio, st.PlanEpoch, epoch)
	}
	if !cl.hasEvent(eventlog.WorkerLeft, "b", "") || cl.hasEvent(eventlog.Suspected, "b", "") {
		t.Fatalf("a graceful stop should be WORKER_LEFT without SUSPECTED; events: %v", cl.c.Events(20))
	}

	cl.addWorker("b", 100, "")
	st = cl.waitFor("b to rejoin", 10*time.Second, alive(2))
	if len(st.Workers) != 2 {
		t.Fatalf("the stale entry should be replaced, got %d entries", len(st.Workers))
	}
	for _, w := range st.Workers {
		if w.AssignedRatio != 0.5 {
			t.Fatalf("after rejoin %s has ratio %v, want 0.5", w.Name, w.AssignedRatio)
		}
	}
}

func TestJoinTokenEnforced(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) { c.JoinToken = "secret" })
	intruder := cl.addWorker("intruder", 100, "wrong")
	select {
	case err := <-intruder.errc:
		if !errors.Is(err, worker.ErrRejected) {
			t.Fatalf("err = %v, want ErrRejected", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker with a wrong token was not rejected")
	}
	cl.addWorker("member", 100, "secret")
	cl.waitFor("member to join", 10*time.Second, alive(1))
}

func TestControlRequiresAdminTokenAndKnownWorker(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) { c.AdminToken = "admin" })
	cl.addWorker("w", 100, "")
	cl.waitFor("w", 10*time.Second, alive(1))
	ctl := &pb.WorkerControl{Action: pb.WorkerControl_HEAL}
	if _, err := cl.c.Control(cl.ctx, &pb.ControlRequest{WorkerName: "w", Control: ctl, AdminToken: "nope"}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("wrong token: %v, want PermissionDenied", err)
	}
	if _, err := cl.c.Control(cl.ctx, &pb.ControlRequest{WorkerName: "nobody", Control: ctl, AdminToken: "admin"}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown worker: %v, want NotFound", err)
	}
	if _, err := cl.c.Control(cl.ctx, &pb.ControlRequest{WorkerName: "w", Control: ctl, AdminToken: "admin"}); err != nil {
		t.Fatal(err)
	}
}

func TestCrashMidJobIsReassigned(t *testing.T) {
	cl := newCluster(t, fast(false))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	victim := cl.addWorker("victim", 100, "")
	cl.waitFor("3 workers", 10*time.Second, alive(3))

	// Freeze the victim so its chunk is guaranteed to be unfinished when it
	// crashes, however fast the machine. (Slowing it was not enough: on fast
	// CI runners the chunk finished before the crash.) The crash comes well
	// before the frozen worker would be suspected for missed heartbeats.
	cl.control("victim", pb.WorkerControl_FREEZE, 0)
	type out struct {
		res *pb.JobResult
		err error
	}
	done := make(chan out, 1)
	go func() {
		res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 7, NumItems: 30})
		done <- out{res, err}
	}()
	time.Sleep(150 * time.Millisecond)
	victim.Abort()

	cl.waitFor("victim SUSPECTED", 5*time.Second, inState("victim", pb.WorkerState_SUSPECTED))
	var o out
	select {
	case o = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("job did not finish after the crash")
	}
	if o.err != nil {
		t.Fatal(o.err)
	}
	if _, err := client.Verify(o.res.Checksums, 7, 30, "all", nil); err != nil {
		t.Fatal(err)
	}
	if o.res.ReassignedChunks == 0 || !cl.hasEvent(eventlog.Reassign, "victim", "connection lost") {
		t.Fatalf("expected the victim's chunk to be reassigned; events: %v", cl.c.Events(20))
	}
	cl.waitFor("victim DEAD", 5*time.Second, inState("victim", pb.WorkerState_DEAD))
	if !cl.hasEvent(eventlog.Dead, "victim", "did not reconnect") {
		t.Fatalf("expected DEAD for not reconnecting; events: %v", cl.c.Events(20))
	}
}

func TestHangIsDetectedByHeartbeatsThenHealed(t *testing.T) {
	cl := newCluster(t, fast(false))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.addWorker("victim", 100, "")
	cl.waitFor("3 workers", 10*time.Second, alive(3))

	cl.control("victim", pb.WorkerControl_FREEZE, 0)
	res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 9, NumItems: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Verify(res.Checksums, 9, 30, "all", nil); err != nil {
		t.Fatal(err)
	}
	if !cl.hasEvent(eventlog.Suspected, "victim", "missed heartbeats") {
		t.Fatalf("a frozen worker should be suspected for missed heartbeats; events: %v", cl.c.Events(20))
	}
	cl.waitFor("victim DEAD", 5*time.Second, inState("victim", pb.WorkerState_DEAD))
	if !cl.hasEvent(eventlog.Dead, "victim", "missed heartbeats") {
		t.Fatalf("expected DEAD for missed heartbeats; events: %v", cl.c.Events(20))
	}

	// A hung worker keeps its silent session: it stays DEAD (no reconnect
	// flapping) until its heartbeats resume, then recovers on that session.
	time.Sleep(600 * time.Millisecond)
	if st := cl.c.State(); find(st, "victim").State != pb.WorkerState_DEAD || cl.hasEvent(eventlog.WorkerJoined, "victim", "id=4") {
		t.Fatalf("frozen victim should stay DEAD without reconnecting; events: %v", cl.c.Events(20))
	}
	cl.control("victim", pb.WorkerControl_HEAL, 0)
	cl.waitFor("victim ALIVE", 5*time.Second, inState("victim", pb.WorkerState_ALIVE))
	if !cl.hasEvent(eventlog.Recovered, "victim", "heartbeats resumed") {
		t.Fatalf("expected RECOVERED; events: %v", cl.c.Events(20))
	}
	res, err = cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 10, NumItems: 30})
	if err != nil {
		t.Fatal(err)
	}
	if res.ReassignedChunks != 0 || len(res.Timings) != 3 {
		t.Fatalf("after healing, all 3 workers should complete their chunks: reassigned=%d chunks=%d", res.ReassignedChunks, len(res.Timings))
	}
}

func TestAdaptiveReshardOnSlowdownAndRecovery(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.addWorker("victim", 100, "")
	cl.waitFor("3 workers", 10*time.Second, alive(3))
	cl.run(30)
	cl.waitFor("throughput measured", 15*time.Second, func(st *pb.ClusterState) bool {
		for _, w := range st.Workers {
			if w.ItemsPerS == 0 {
				return false
			}
		}
		return true
	})

	cl.control("victim", pb.WorkerControl_SLOW, 4)
	cl.waitFor("victim's share to drop", 20*time.Second, func(st *pb.ClusterState) bool {
		return find(st, "victim").AssignedRatio < 0.2
	})
	if !cl.hasEvent(eventlog.Reshard, "", "reason=DRIFT") {
		t.Fatalf("expected a drift re-shard; events: %v", cl.c.Events(20))
	}

	// Thanks to the min-share floor the victim is still measured, so its
	// recovery is noticed and it gets work back.
	cl.control("victim", pb.WorkerControl_HEAL, 0)
	cl.waitFor("victim's share to recover", 20*time.Second, func(st *pb.ClusterState) bool {
		return find(st, "victim").AssignedRatio > 0.25
	})
}

func TestStaticModeNeverReshardsOnDrift(t *testing.T) {
	cl := newCluster(t, fast(false))
	cl.addWorker("a", 100, "")
	cl.addWorker("victim", 100, "")
	cl.waitFor("2 workers", 10*time.Second, alive(2))
	cl.run(20)
	cl.control("victim", pb.WorkerControl_SLOW, 4)
	// Drift should still be measured in static mode; under -race on a slow
	// runner it can take longer than the nominal few checks to show.
	cl.waitFor("victim's drift", 15*time.Second, func(st *pb.ClusterState) bool { return find(st, "victim").Drift >= 0.2 })
	time.Sleep(time.Second) // five more drift checks, well past the hysteresis
	if cl.hasEvent(eventlog.Reshard, "", "reason=DRIFT") {
		t.Fatal("static mode must not re-shard on drift")
	}
}

func TestCrashActionReachesWorker(t *testing.T) {
	cl := newCluster(t, fast(false))
	victim := cl.addWorker("victim", 100, "")
	crashed := make(chan int, 1)
	victim.SetExit(func(code int) { crashed <- code; victim.Abort() })
	cl.waitFor("victim", 10*time.Second, alive(1))

	cl.control("victim", pb.WorkerControl_CRASH, 0)
	select {
	case code := <-crashed:
		if code != 3 {
			t.Fatalf("exit code %d, want 3", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("crash action never reached the worker")
	}
	cl.waitFor("victim SUSPECTED", 5*time.Second, inState("victim", pb.WorkerState_SUSPECTED))
}

func TestSetAdaptiveAndReset(t *testing.T) {
	cl := newCluster(t, fast(false))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.addWorker("victim", 100, "")
	cl.waitFor("3 workers", 10*time.Second, alive(3))
	cl.run(30)
	cl.control("victim", pb.WorkerControl_SLOW, 4)

	// Static at start: switching adaptive on at runtime lets the loop react.
	cl.c.SetAdaptive(true)
	if !cl.c.State().Adaptive || !cl.hasEvent(eventlog.Mode, "", "adaptive=true") {
		t.Fatal("SetAdaptive(true) not applied")
	}
	cl.waitFor("victim's share to drop", 20*time.Second, func(st *pb.ClusterState) bool {
		return find(st, "victim").AssignedRatio < 0.2
	})

	cl.c.Reset()
	st := cl.c.State()
	if st.Adaptive {
		t.Fatal("Reset should restore the configured (static) mode")
	}
	for _, w := range st.Workers {
		if math.Abs(w.AssignedRatio-1.0/3) > 1e-9 {
			t.Fatalf("after reset %s has ratio %v, want 1/3", w.Name, w.AssignedRatio)
		}
	}
	if !cl.hasEvent(eventlog.Reset, "", "healed 3 workers") {
		t.Fatalf("expected a RESET event; events: %v", cl.c.Events(10))
	}
	// The victim was healed: its measured throughput climbs back to its peers'.
	cl.waitFor("victim healed", 20*time.Second, func(st *pb.ClusterState) bool {
		v, a := find(st, "victim").ItemsPerS, find(st, "a").ItemsPerS
		return v > 0 && a > 0 && v > 0.6*a
	})
}

func TestStandbyAndFreshStart(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) {
		fast(true)(c)
		c.Standby = true
		c.ResultsDir = filepath.Join(t.TempDir(), "results", "first")
	})
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 50, "")
	cl.addWorker("c", 25, "")
	st := cl.waitFor("3 workers", 10*time.Second, alive(3))
	if !st.Standby {
		t.Fatal("cluster should start in standby")
	}
	if _, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 1, NumItems: 10}); status.Code(err) != codes.Unavailable {
		t.Fatalf("job in standby: %v, want Unavailable", err)
	}

	firstDir := cl.c.ResultsDir()
	if err := cl.c.Start(); err != nil {
		t.Fatal(err)
	}
	// Fresh run: everything restarts from zero and the workers rejoin.
	st = cl.c.State()
	if st.Standby || st.PlanEpoch != 0 || st.JobsCompleted != 0 || len(st.Workers) != 0 {
		t.Fatalf("right after Start: %+v", st)
	}
	events := cl.c.Events(10)
	if len(events) == 0 || events[0].Type != eventlog.Start || events[0].Epoch != 0 {
		t.Fatalf("the fresh run should begin with START at epoch 0; events: %v", events)
	}
	st = cl.waitFor("workers to rejoin", 10*time.Second, alive(3))
	if st.PlanEpoch != 3 {
		t.Fatalf("after 3 rejoins the epoch should be 3, got %d", st.PlanEpoch)
	}
	if cl.c.ResultsDir() == firstDir {
		t.Fatal("a fresh run should write to a new results directory")
	}
	if _, err := os.Stat(filepath.Join(cl.c.ResultsDir(), "events.csv")); err != nil {
		t.Fatal(err)
	}
	res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 2, NumItems: 30})
	if err != nil {
		t.Fatal(err)
	}
	if res.JobId != 1 {
		t.Fatalf("job ids restart at 1, got %d", res.JobId)
	}

	cl.c.Standby("test")
	if _, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 3, NumItems: 10}); status.Code(err) != codes.Unavailable {
		t.Fatalf("job after Standby: %v, want Unavailable", err)
	}
}

func TestIdleStandby(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) {
		fast(true)(c)
		c.IdleStandby = 300 * time.Millisecond
	})
	cl.addWorker("a", 100, "")
	cl.waitFor("worker", 10*time.Second, alive(1))
	// Someone watching keeps it running…
	for range 6 {
		cl.c.Touch()
		time.Sleep(100 * time.Millisecond)
	}
	if cl.c.State().Standby {
		t.Fatal("went to standby while being watched")
	}
	// …nobody watching sends it to standby.
	cl.waitFor("idle standby", 5*time.Second, func(st *pb.ClusterState) bool { return st.Standby })
	if !cl.hasEvent(eventlog.Standby, "", "nobody viewed") {
		t.Fatalf("expected an idle STANDBY event; events: %v", cl.c.Events(10))
	}
}

func TestConfigFileHasNoSecrets(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) {
		c.AdminToken, c.JoinToken = "admin-secret", "join-secret"
	})
	check := func(when string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(cl.c.ResultsDir(), "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "admin-secret") || strings.Contains(string(b), "join-secret") {
			t.Fatalf("%s: config.json leaks a token: %s", when, b)
		}
		if !strings.Contains(string(b), `"AdminToken": "(set)"`) {
			t.Fatalf("%s: config.json should say the token is set", when)
		}
	}
	check("at start")
	if err := cl.c.Start(); err != nil {
		t.Fatal(err)
	}
	check("after a fresh start")
}

func TestJobCutOffByFreshStartIsNotRecorded(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("only", 100, "")
	cl.waitFor("1 worker", 10*time.Second, alive(1))
	cl.control("only", pb.WorkerControl_FREEZE, 0) // the job cannot finish on its own

	done := make(chan error, 1)
	go func() {
		_, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 3, NumItems: 30})
		done <- err
	}()
	time.Sleep(150 * time.Millisecond)
	if err := cl.c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; status.Code(err) != codes.Aborted {
		t.Fatalf("the cut-off job: %v, want Aborted", err)
	}
	if jobs := cl.c.Jobs(10); len(jobs) != 0 {
		t.Fatalf("the new run should start with no jobs, got %+v", jobs)
	}
}

func TestControlCommandsAreLogged(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("w", 100, "")
	cl.waitFor("1 worker", 10*time.Second, alive(1))
	cl.control("w", pb.WorkerControl_SLOW, 3)
	cl.control("w", pb.WorkerControl_HEAL, 0)
	if !cl.hasEvent(eventlog.Control, "w", "action=SLOW factor=3") || !cl.hasEvent(eventlog.Control, "w", "action=HEAL") {
		t.Fatalf("commands should appear in the event log; events: %v", cl.c.Events(10))
	}
	if err := cl.c.ControlWorker("ghost", &pb.WorkerControl{Action: pb.WorkerControl_HEAL}); err == nil {
		t.Fatal("a command to an unknown worker should fail")
	}
	if cl.hasEvent(eventlog.Control, "ghost", "") {
		t.Fatal("a command that was not delivered must not be logged")
	}
}

func TestClassifyAsksEveryWorker(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 50, "")
	cl.waitFor("2 workers", 10*time.Second, alive(2))

	img := kernel.Pixels(42, 3)
	want := kernel.NewProcessor(kernel.Default).Classify(img, 1)
	answers, err := cl.c.Classify(cl.ctx, img)
	if err != nil {
		t.Fatal(err)
	}
	if len(answers) != 2 {
		t.Fatalf("answers: %+v, want one per worker", answers)
	}
	for _, a := range answers {
		// A local round trip can measure 0 ms on Windows, whose clock is coarser.
		if a.Digit != want || a.RoundTripMs < 0 {
			t.Fatalf("answer %+v, want digit %d", a, want)
		}
	}
	// A frozen worker does not answer; the others still do.
	cl.control("b", pb.WorkerControl_FREEZE, 0)
	answers, err = cl.c.Classify(cl.ctx, img)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range answers {
		if (a.Worker == "b") != (a.Digit == -1) {
			t.Fatalf("with b frozen: %+v", answers)
		}
	}
	if _, err := cl.c.Classify(cl.ctx, make([]byte, 10)); err == nil {
		t.Fatal("an image must have 64 pixels")
	}
}

func TestLastJobDigits(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 50, "")
	cl.waitFor("2 workers", 10*time.Second, alive(2))
	if cl.c.LastJob(4, 8) != nil {
		t.Fatal("no job has run yet")
	}
	res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 11, NumItems: 300})
	if err != nil {
		t.Fatal(err)
	}
	d := cl.c.LastJob(4, 8)
	if d == nil || d.JobID != res.JobId || d.Items != 300 {
		t.Fatalf("last job: %+v", d)
	}
	if got := float64(d.Correct) / 300; math.Abs(got-res.Accuracy) > 1e-9 {
		t.Fatalf("correct %d/300 does not match accuracy %v", d.Correct, res.Accuracy)
	}
	total := 0
	for _, n := range d.ByWorker {
		total += n
	}
	if total != 300 || len(d.ByWorker) != 2 {
		t.Fatalf("images per worker: %v", d.ByWorker)
	}
	for _, s := range d.Sample {
		if len(s.Pixels) != 64 || s.Worker == "" || s.Digit != int(res.Checksums[s.Item]) {
			t.Fatalf("bad sample %+v", s)
		}
	}
}

func TestMeasuredSpeedIsReported(t *testing.T) {
	cl := newCluster(t, fast(true))
	cl.addWorker("emulated", 60, "")
	cl.addWorker("real", 0, "") // speed 0: benchmark this machine
	st := cl.waitFor("2 workers", 15*time.Second, alive(2))
	for _, w := range st.Workers {
		if w.SpeedMeasured != (w.Name == "real") || w.SpeedScore <= 0 {
			t.Fatalf("worker %s: measured=%v speed=%v", w.Name, w.SpeedMeasured, w.SpeedScore)
		}
	}
}

func TestWorkStealingAbsorbsASlowdownWithinAJob(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) {
		fast(false)(c) // a fixed plan, so only stealing can help
		// On a busy runner the slowed worker's heartbeats can lag; a patient
		// detector keeps reassignment from doing stealing's job.
		c.SuspectAfter, c.DeadAfter = 20, 40
	})
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.addWorker("slowed", 100, "")
	cl.waitFor("3 workers", 10*time.Second, alive(3))
	for seed := range uint64(3) { // measure everyone's rate first
		if _, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: seed, NumItems: 90}); err != nil {
			t.Fatal(err)
		}
	}
	cl.control("slowed", pb.WorkerControl_SLOW, 10)

	run := func(seed uint64) *pb.JobResult {
		t.Helper()
		res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: seed, NumItems: 300})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Verify(res.Checksums, seed, 300, "all", nil); err != nil {
			t.Fatalf("job %d: %v", seed, err)
		}
		return res
	}
	steals := func() int {
		n := 0
		for _, e := range cl.c.Events(1000) {
			if e.Type == eventlog.Steal {
				n++
			}
		}
		return n
	}
	before := steals() // the warm-up may have balanced a few leftover images
	cl.c.SetStealing(false)
	without := run(10)
	time.Sleep(6 * time.Second) // past the summary interval: anything pending is logged
	if steals() != before {
		t.Fatal("no steals while stealing is off")
	}
	cl.c.SetStealing(true)
	start := time.Now()
	with := run(11)
	// The summary of the first steals after a quiet period is logged at once.
	if !cl.hasEvent(eventlog.Steal, "", "slowed:") {
		t.Fatalf("the idle workers should have stolen from the slowed one; events: %v", cl.c.Events(20))
	}
	best := with.LatencyMs // one job is noisy under -race on a slow runner
	for seed := uint64(12); seed < 16; seed++ {
		best = min(best, run(seed).LatencyMs)
	}
	// Steals happen in every job, but are summarized at most every 5 s.
	if n, most := steals()-before, int(time.Since(start)/(5*time.Second))+2; n > most {
		t.Fatalf("%d steal events in %v; the log should get at most %d", n, time.Since(start).Round(time.Second), most)
	}
	if best > 0.6*without.LatencyMs {
		t.Fatalf("with stealing at best %.0f ms, without %.0f ms: expected a large reduction", best, without.LatencyMs)
	}
	t.Logf("job latency without stealing %.0f ms, with at best %.0f ms", without.LatencyMs, best)
}

func TestJoinOverTheWeb(t *testing.T) {
	cfg, err := config.ParseCoordinator(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	fast(true)(&cfg)
	cfg.ResultsDir = t.TempDir()
	cfg.UsersFile = filepath.Join(t.TempDir(), "users.json")
	cfg.JoinToken = "join-secret"
	c, err := coordinator.New(cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	lis, _ := net.Listen("tcp", "127.0.0.1:0")
	httpLis, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, lis, httpLis) }()
	t.Cleanup(func() { cancel(); <-done })
	web := "http://" + httpLis.Addr().String()

	start := func(name, token string) *worker.Worker {
		w := worker.New(config.Worker{CoordinatorAddr: web, Name: name, Speed: 100, Threads: 1, JoinToken: token, Host: "guest"}, quiet)
		wctx, stop := context.WithCancel(ctx)
		go w.Run(wctx)
		t.Cleanup(func() { stop(); w.Abort() })
		return w
	}
	start("intruder", "wrong")
	start("guest", "join-secret")
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := c.State()
		if len(st.Workers) == 1 && st.Workers[0].Name == "guest" && st.Workers[0].State == pb.WorkerState_ALIVE {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("only the worker with the join code should join over the web: %v", st.Workers)
		}
		time.Sleep(50 * time.Millisecond)
	}
	res, err := c.SubmitJob(ctx, &pb.JobRequest{JobSeed: 4, NumItems: 120})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Verify(res.Checksums, 4, 120, "all", nil); err != nil {
		t.Fatal(err)
	}
}

func TestNoWebJoinWithoutAJoinCode(t *testing.T) {
	cfg, _ := config.ParseCoordinator(nil, io.Discard)
	cfg.ResultsDir = t.TempDir()
	cfg.UsersFile = filepath.Join(t.TempDir(), "users.json")
	c, err := coordinator.New(cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	lis, _ := net.Listen("tcp", "127.0.0.1:0")
	httpLis, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx, lis, httpLis) }()
	t.Cleanup(func() { cancel(); <-done })
	res, err := http.Get("http://" + httpLis.Addr().String() + "/join")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("/join without a join code: %d, want 404", res.StatusCode)
	}
}
