// Package showcase runs scripted demonstration scenarios against a live
// cluster, from the dashboard: it injects faults on a timeline, narrates each
// step and measures what the cluster did (detection times, re-shard delays,
// job latency before and after), so a visitor sees the system's behaviour
// and the numbers behind it without touching a terminal.
//
// Workers are picked by declared-speed rank, so scenarios work with any
// cluster of three or more workers. Narration is sent as message keys plus
// arguments so the page can show it in any language.
package showcase

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

// Cluster is what scenarios act on (the coordinator).
type Cluster interface {
	State() *pb.ClusterState
	Events(n int) []eventlog.Event
	Jobs(n int) []eventlog.Job
	ControlWorker(name string, ctl *pb.WorkerControl) error
	SetAdaptive(on bool)
	SetStealing(on bool)
	Reset()
	Announce(typ, details string)
}

var (
	ErrBusy       = errors.New("a scenario is already running")
	ErrUnknown    = errors.New("unknown scenario")
	ErrFewWorkers = errors.New("scenarios need at least 3 alive workers")
	errStopped    = errors.New("stopped")
)

// Metric is one measured number on the results card. Key names the quantity
// (translated by the page); Worker, when set, says which worker it is about.
type Metric struct {
	Key    string  `json:"key"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"` // "ms", "s", "%", "count"
	Worker string  `json:"worker,omitempty"`
}

type Result struct {
	Scenario   string   `json:"scenario"`
	StartedMs  int64    `json:"startedMs"`
	FinishedMs int64    `json:"finishedMs"`
	Completed  bool     `json:"completed"`
	Error      string   `json:"error,omitempty"`
	Metrics    []Metric `json:"metrics"`
}

type Status struct {
	Running   bool              `json:"running"`
	Scenario  string            `json:"scenario,omitempty"`
	Step      string            `json:"step,omitempty"` // message key
	Args      map[string]string `json:"args,omitempty"`
	StartedMs int64             `json:"startedMs,omitempty"`
	TotalMs   int64             `json:"totalMs,omitempty"` // expected duration
}

// Info describes a scenario for the page.
type Info struct {
	Name       string `json:"name"`
	DurationMs int64  `json:"durationMs"`
}

type scenario struct {
	name     string
	duration time.Duration
	run      func(*run) error
}

var catalog = []scenario{
	{"tour", 150 * time.Second, runTour},
	{"adapt", 110 * time.Second, runAdapt},
	{"crash", 45 * time.Second, runCrash},
	{"hang", 40 * time.Second, runHang},
	{"compare", 230 * time.Second, runCompare},
}

type Runner struct {
	c     Cluster
	scale float64 // multiplies every scenario delay; tests shrink it

	mu     sync.Mutex
	status Status
	cancel context.CancelFunc
	done   chan struct{}
	last   *Result
}

func New(c Cluster) *Runner { return &Runner{c: c, scale: 1} }

func (r *Runner) Catalog() []Info {
	out := make([]Info, len(catalog))
	for i, s := range catalog {
		out[i] = Info{Name: s.name, DurationMs: s.duration.Milliseconds()}
	}
	return out
}

func (r *Runner) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := r.status
	if st.Args != nil {
		args := make(map[string]string, len(st.Args))
		for k, v := range st.Args {
			args[k] = v
		}
		st.Args = args
	}
	return st
}

// Last returns the result of the most recent scenario, or nil.
func (r *Runner) Last() *Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		return nil
	}
	cp := *r.last
	cp.Metrics = append([]Metric(nil), r.last.Metrics...)
	return &cp
}

// Start launches a scenario in the background.
func (r *Runner) Start(name string) error {
	var sc *scenario
	for i := range catalog {
		if catalog[i].name == name {
			sc = &catalog[i]
		}
	}
	if sc == nil {
		return fmt.Errorf("%w: %q", ErrUnknown, name)
	}
	ranks := aliveBySpeed(r.c.State())
	if len(ranks) < 3 {
		return ErrFewWorkers
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.Running {
		return ErrBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	r.cancel, r.done = cancel, make(chan struct{})
	r.status = Status{Running: true, Scenario: name, StartedMs: now.UnixMilli(), TotalMs: r.scaled(sc.duration).Milliseconds()}
	x := &run{r: r, ctx: ctx, ranks: ranks, start: now, res: &Result{Scenario: name, StartedMs: now.UnixMilli()}}
	go r.execute(sc, x)
	return nil
}

// Stop cancels the running scenario (if any) and waits for its cleanup.
func (r *Runner) Stop() {
	r.mu.Lock()
	cancel, done := r.cancel, r.done
	r.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (r *Runner) execute(sc *scenario, x *run) {
	r.c.Announce(eventlog.Scenario, "start "+sc.name)
	err := sc.run(x)
	if err != nil {
		// Stopped or failed half-way: leave the cluster clean.
		r.c.Reset()
	}
	x.res.FinishedMs = time.Now().UnixMilli()
	x.res.Completed = err == nil
	switch {
	case err == nil:
		r.c.Announce(eventlog.Scenario, "done "+sc.name)
	case errors.Is(err, errStopped):
		x.res.Error = "stopped"
		r.c.Announce(eventlog.Scenario, "stopped "+sc.name)
	default:
		x.res.Error = err.Error()
		r.c.Announce(eventlog.Scenario, "failed "+sc.name+": "+err.Error())
	}
	r.mu.Lock()
	r.last = x.res
	r.status = Status{}
	close(r.done)
	r.cancel, r.done = nil, nil
	r.mu.Unlock()
}

func (r *Runner) scaled(d time.Duration) time.Duration { return time.Duration(float64(d) * r.scale) }

// aliveBySpeed lists alive workers, fastest first: by measured throughput
// when every one of them has been measured, otherwise by declared speed.
// Measured throughput is what makes a real machine comparable with emulated
// ones, whose declared scores are relative to their own host.
func aliveBySpeed(st *pb.ClusterState) []string {
	ws, speed := alive(st)
	sort.SliceStable(ws, func(i, j int) bool { return speed(ws[i]) > speed(ws[j]) })
	names := make([]string, len(ws))
	for i, w := range ws {
		names[i] = w.Name
	}
	return names
}

// alive returns the alive workers and how to compare their speeds.
func alive(st *pb.ClusterState) ([]*pb.WorkerInfo, func(*pb.WorkerInfo) float64) {
	ws := make([]*pb.WorkerInfo, 0, len(st.Workers))
	measured := true
	for _, w := range st.Workers {
		if w.State == pb.WorkerState_ALIVE {
			ws = append(ws, w)
			measured = measured && w.ItemsPerS > 0
		}
	}
	if measured {
		return ws, func(w *pb.WorkerInfo) float64 { return w.ItemsPerS }
	}
	return ws, func(w *pb.WorkerInfo) float64 { return w.SpeedScore }
}

// ---------------------------------------------------------------------------
// Scenario toolkit
// ---------------------------------------------------------------------------

type run struct {
	r     *Runner
	ctx   context.Context
	ranks []string // alive workers when the scenario started, fastest first
	start time.Time
	res   *Result
}

// say moves the narration to a new step; args are key/value pairs.
func (x *run) say(step string, args ...string) {
	m := map[string]string{}
	for i := 0; i+1 < len(args); i += 2 {
		m[args[i]] = args[i+1]
	}
	x.r.mu.Lock()
	x.r.status.Step, x.r.status.Args = step, m
	x.r.mu.Unlock()
	x.r.c.Announce(eventlog.Scenario, "step "+step+" "+strings.Join(args, " "))
}

func (x *run) wait(d time.Duration) error {
	select {
	case <-time.After(x.r.scaled(d)):
		return nil
	case <-x.ctx.Done():
		return errStopped
	}
}

// waitUntil sleeps until (scaled) offset d after t.
func (x *run) waitUntil(t time.Time, d time.Duration) error {
	return x.wait(time.Duration(float64(time.Until(t.Add(x.r.scaled(d)))) / x.r.scale))
}

// waitFor polls cond until it holds or the (scaled) timeout passes.
func (x *run) waitFor(timeout time.Duration, cond func() bool) (bool, error) {
	deadline := time.Now().Add(x.r.scaled(timeout))
	for {
		if cond() {
			return true, nil
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-time.After(50 * time.Millisecond):
		case <-x.ctx.Done():
			return false, errStopped
		}
	}
}

func (x *run) control(worker string, action pb.WorkerControl_Action, factor float64) error {
	return x.r.c.ControlWorker(worker, &pb.WorkerControl{Action: action, Factor: factor})
}

func (x *run) metric(key string, value float64, unit, worker string) {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return
	}
	x.res.Metrics = append(x.res.Metrics, Metric{Key: key, Value: value, Unit: unit, Worker: worker})
}

// eventAfter finds the first event of the given type (and worker, and detail
// substring) recorded at or after t.
func (x *run) eventAfter(t time.Time, typ, worker, detail string) (time.Time, bool) {
	for _, e := range x.r.c.Events(1000) {
		if e.UnixMs >= t.UnixMilli() && e.Type == typ && (worker == "" || e.Worker == worker) && strings.Contains(e.Details, detail) {
			return time.UnixMilli(e.UnixMs), true
		}
	}
	return time.Time{}, false
}

func (x *run) countAfter(t time.Time, typ, worker string) int {
	n := 0
	for _, e := range x.r.c.Events(1000) {
		if e.UnixMs >= t.UnixMilli() && e.Type == typ && (worker == "" || e.Worker == worker) {
			n++
		}
	}
	return n
}

// awaitEvent waits for an event after t and records the delay as a metric.
func (x *run) awaitEvent(t time.Time, timeout time.Duration, typ, worker, detail, key string) (time.Time, bool, error) {
	var at time.Time
	ok, err := x.waitFor(timeout, func() bool {
		var found bool
		at, found = x.eventAfter(t, typ, worker, detail)
		return found
	})
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	x.metric(key, at.Sub(t).Seconds(), "s", worker)
	return at, true, nil
}

// latency returns the median latency of successful jobs finished in [from, to].
func (x *run) latency(from, to time.Time) float64 {
	var l []float64
	for _, j := range x.r.c.Jobs(1000) {
		if j.OK && j.UnixMs >= from.UnixMilli() && j.UnixMs <= to.UnixMilli() {
			l = append(l, j.LatencyMs)
		}
	}
	if len(l) == 0 {
		return math.NaN()
	}
	sort.Float64s(l)
	return l[len(l)/2]
}

func (x *run) failedSince(t time.Time) int {
	n := 0
	for _, j := range x.r.c.Jobs(1000) {
		if !j.OK && j.UnixMs >= t.UnixMilli() {
			n++
		}
	}
	return n
}

func (x *run) share(worker string) float64 {
	for _, w := range x.r.c.State().Workers {
		if w.Name == worker {
			return w.AssignedRatio
		}
	}
	return math.NaN()
}

func (x *run) worker(rank int) string { return x.ranks[min(rank, len(x.ranks)-1)] }

func (x *run) since(d time.Duration) time.Time { return time.Now().Add(-x.r.scaled(d)) }

// ---------------------------------------------------------------------------
// Building blocks shared by the scenarios
// ---------------------------------------------------------------------------

// slowdown slows w 3×, waits for the adaptive re-shard, holds, then heals and
// waits for its share to come back. It records latency and timing metrics.
func slowdown(x *run, w string, hold time.Duration) error {
	// This scenario is about re-balancing between jobs. Work stealing would
	// absorb the slowdown inside each job and hide what is being measured, so
	// it is off for the duration (the comparison scenario measures it).
	if x.r.c.State().WorkStealing {
		x.r.c.SetStealing(false)
		defer x.r.c.SetStealing(true)
	}
	before := x.share(w)
	baseline := x.latency(x.since(15*time.Second), time.Now())
	x.metric("lat_baseline", baseline, "ms", "")
	t := time.Now()
	if err := x.control(w, pb.WorkerControl_SLOW, 3); err != nil {
		return err
	}
	x.say("slow", "worker", w)
	at, ok, err := x.awaitEvent(t, 45*time.Second, eventlog.Reshard, "", "reason=DRIFT", "time_to_reshard")
	if err != nil {
		return err
	}
	if ok {
		x.metric("lat_slowed", x.latency(t.Add(x.r.scaled(3*time.Second)), at), "ms", "")
		x.metric("share_before", 100*before, "%", w)
		x.metric("share_after", 100*x.share(w), "%", w)
		x.say("resharded", "worker", w)
		if err := x.waitUntil(at, hold); err != nil {
			return err
		}
		x.metric("lat_after_reshard", x.latency(at.Add(x.r.scaled(5*time.Second)), time.Now()), "ms", "")
	} else if err := x.wait(hold); err != nil {
		return err
	}
	t = time.Now()
	if err := x.control(w, pb.WorkerControl_HEAL, 0); err != nil {
		return err
	}
	x.say("heal_slow", "worker", w)
	if _, _, err := x.awaitEvent(t, 45*time.Second, eventlog.Reshard, "", "reason=DRIFT", "time_to_restore_share"); err != nil {
		return err
	}
	return nil
}

// crash crashes w and measures detection, reassignment, death and rejoin.
func crash(x *run, w string) error {
	t := time.Now()
	if err := x.control(w, pb.WorkerControl_CRASH, 0); err != nil {
		return err
	}
	x.say("crash", "worker", w)
	if _, _, err := x.awaitEvent(t, 10*time.Second, eventlog.Suspected, w, "", "detect_crash"); err != nil {
		return err
	}
	if _, _, err := x.awaitEvent(t, 15*time.Second, eventlog.Dead, w, "", "time_to_dead"); err != nil {
		return err
	}
	x.say("crash_dead", "worker", w)
	_, ok, err := x.awaitEvent(t, 30*time.Second, eventlog.WorkerJoined, w, "", "time_to_rejoin")
	if err != nil {
		return err
	}
	if ok {
		x.say("rejoined", "worker", w)
	}
	x.metric("reassigned_chunks", float64(x.countAfter(t, eventlog.Reassign, w)), "count", w)
	return nil
}

// hang freezes w, measures heartbeat-based detection, then heals it.
func hang(x *run, w string) error {
	t := time.Now()
	if err := x.control(w, pb.WorkerControl_FREEZE, 0); err != nil {
		return err
	}
	x.say("hang", "worker", w)
	if _, _, err := x.awaitEvent(t, 12*time.Second, eventlog.Suspected, w, "", "detect_hang"); err != nil {
		return err
	}
	if _, _, err := x.awaitEvent(t, 15*time.Second, eventlog.Dead, w, "", "time_to_dead"); err != nil {
		return err
	}
	x.say("hang_dead", "worker", w)
	if err := x.wait(3 * time.Second); err != nil {
		return err
	}
	h := time.Now()
	if err := x.control(w, pb.WorkerControl_HEAL, 0); err != nil {
		return err
	}
	x.say("heal_hang", "worker", w)
	_, _, err := x.awaitEvent(h, 10*time.Second, eventlog.Recovered, w, "", "time_to_recover")
	return err
}

func finish(x *run) {
	x.metric("failed_jobs", float64(x.failedSince(x.start)), "count", "")
	x.say("done")
}

// ---------------------------------------------------------------------------
// Scenarios
// ---------------------------------------------------------------------------

func runTour(x *run) error {
	x.say("intro")
	if err := x.wait(10 * time.Second); err != nil {
		return err
	}
	if err := slowdown(x, x.worker(1), 20*time.Second); err != nil {
		return err
	}
	if err := crash(x, x.worker(2)); err != nil {
		return err
	}
	if err := hang(x, x.worker(3)); err != nil {
		return err
	}
	finish(x)
	return nil
}

func runAdapt(x *run) error {
	x.say("intro")
	if err := x.wait(15 * time.Second); err != nil {
		return err
	}
	if err := slowdown(x, x.worker(1), 25*time.Second); err != nil {
		return err
	}
	x.metric("lat_healed", x.latency(x.since(10*time.Second), time.Now()), "ms", "")
	finish(x)
	return nil
}

func runCrash(x *run) error {
	if err := crash(x, x.worker(2)); err != nil {
		return err
	}
	finish(x)
	return nil
}

func runHang(x *run) error {
	if err := hang(x, x.worker(len(x.ranks)-1)); err != nil {
		return err
	}
	finish(x)
	return nil
}

// runCompare runs the same 3× slowdown twice — once with a static plan, once
// adaptive — and compares job latency over the same window after each.
func runCompare(x *run) error {
	w := x.worker(1)
	// Each phase reports latency right after the slowdown (the first 10 s:
	// how fast the cluster reacts) and once it has settled (15–40 s).
	phase := func(adaptive, stealing bool, step string) (settled, first float64, err error) {
		x.r.c.Reset()
		x.r.c.SetAdaptive(adaptive)
		x.r.c.SetStealing(stealing)
		x.say(step, "worker", w)
		if err := x.wait(15 * time.Second); err != nil {
			return 0, 0, err
		}
		t := time.Now()
		if err := x.control(w, pb.WorkerControl_SLOW, 3); err != nil {
			return 0, 0, err
		}
		x.say(step+"_slow", "worker", w)
		if err := x.wait(40 * time.Second); err != nil {
			return 0, 0, err
		}
		settled = x.latency(t.Add(x.r.scaled(15*time.Second)), time.Now())
		first = x.latency(t, t.Add(x.r.scaled(10*time.Second)))
		if err := x.control(w, pb.WorkerControl_HEAL, 0); err != nil {
			return 0, 0, err
		}
		return settled, first, nil
	}

	x.r.c.Reset()
	x.say("intro", "worker", w)
	if err := x.wait(15 * time.Second); err != nil {
		return err
	}
	baseline := x.latency(x.since(10*time.Second), time.Now())
	x.metric("lat_baseline", baseline, "ms", "")
	// Capacity before any slowdown, measured where possible, so that a real
	// machine and emulated ones are counted in the same unit.
	var total, sw float64
	ws, speed := alive(x.r.c.State())
	for _, info := range ws {
		total += speed(info)
		if info.Name == w {
			sw = speed(info)
		}
	}

	static, _, err := phase(false, false, "static")
	if err != nil {
		return err
	}
	x.metric("lat_static", static, "ms", "")
	adaptive, adaptiveFirst, err := phase(true, false, "adaptive")
	if err != nil {
		return err
	}
	x.metric("lat_adaptive", adaptive, "ms", "")
	x.metric("improvement", 100*(static-adaptive)/static, "%", "")
	stealing, stealingFirst, err := phase(true, true, "stealing")
	if err != nil {
		return err
	}
	x.metric("lat_stealing", stealing, "ms", "")
	x.metric("improvement_stealing", 100*(static-stealing)/static, "%", "")
	x.metric("lat_adaptive_first", adaptiveFirst, "ms", "")
	x.metric("lat_stealing_first", stealingFirst, "ms", "")

	// The best any plan can do: total capacity drops by 2/3 of w's.
	if sw > 0 && total > sw*2/3 {
		x.metric("lat_ideal", baseline*total/(total-sw*2/3), "ms", "")
	}
	x.r.c.Reset()
	finish(x)
	return nil
}
