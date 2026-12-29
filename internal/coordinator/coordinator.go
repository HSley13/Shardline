// Package coordinator implements the Shardline coordinator: the worker
// registry, failure detection, the adaptive shard plan, job dispatch and
// result assembly.
package coordinator

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/HSley13/shardline/internal/auth"
	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/detector"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/metrics"
	"github.com/HSley13/shardline/internal/monitor"
	"github.com/HSley13/shardline/internal/pb"
)

type Coordinator struct {
	pb.UnimplementedCoordinatorServer

	cfg        config.Coordinator // cfg.Adaptive can change at runtime (guarded by mu)
	adaptive0  bool               // the configured mode, restored by Reset
	stealing0  bool               // the configured work stealing, restored by Reset
	log        *slog.Logger
	det        detector.Config
	rec        *eventlog.Recorder
	auth       *auth.Service
	minSamples int
	monCfg     monitor.Config
	// beforeLifecycle runs (outside the lock) before Start and Standby, e.g.
	// to stop a running showcase scenario.
	beforeLifecycle func()

	// mu guards everything below and the mutable fields of each worker.
	mu            sync.Mutex
	workers       map[uint32]*worker // every known session, including SUSPECTED and DEAD
	nextWorkerID  uint32
	epoch         uint64             // incremented on every re-plan
	ratios        map[uint32]float64 // assigned shard ratio per ALIVE worker
	mon           *monitor.Monitor
	jobs          map[uint64]*job
	probes        map[uint64]*probe // single images sent to every worker (see Classify)
	lastJob       *finishedJob      // the latest completed job (see LastJob)
	nextProbe     uint64
	nextJobID     uint64
	jobsCompleted uint64
	run           uint64     // incremented by Start; jobs of an earlier run are not recorded
	stealing      bool       // idle workers take over the tail of slower ranges
	steals        stealTally // steals not yet logged (see flushStealsLocked)
	stealLogged   time.Time  // when steals were last logged
	standby       bool       // no jobs run until Start
	lastViewer    time.Time  // last time someone watched the dashboard
}

// worker is one Connect session. A worker that reconnects gets a new session
// and a new id; the old entry is replaced.
type worker struct {
	id       uint32
	name     string
	host     string
	cores    uint32
	speed    float64 // declared speed_score
	measured bool    // speed came from a benchmark on the worker's own machine
	joined   time.Time

	// Guarded by Coordinator.mu.
	state  pb.WorkerState
	status detector.Status
	window *metrics.Window // items/s per chunk result
	drift  float64         // from the last drift check
	actual float64         // measured share from the last drift check

	send      chan *pb.CoordinatorMessage // drained by the session's sender goroutine
	done      chan struct{}               // closed when the session ends
	closeOnce sync.Once
}

func (w *worker) close() { w.closeOnce.Do(func() { close(w.done) }) }

// open reports whether the session's stream is still up.
func (w *worker) open() bool {
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

// enqueue queues m for the worker's stream without blocking. It fails if the
// session has ended or the queue is full (e.g. a frozen worker); the caller
// then lets the chunk deadline handle it.
func (w *worker) enqueue(m *pb.CoordinatorMessage) bool {
	select {
	case <-w.done:
		return false
	default:
	}
	select {
	case w.send <- m:
		return true
	default:
		return false
	}
}

func New(cfg config.Coordinator, log *slog.Logger) (*Coordinator, error) {
	users, err := auth.New(auth.Config{Path: cfg.UsersFile, InviteCode: cfg.InviteCode})
	if err != nil {
		return nil, fmt.Errorf("user accounts: %w", err)
	}
	rec, err := eventlog.New(cfg.ResultsDir, redacted(cfg))
	if err != nil {
		return nil, fmt.Errorf("results directory: %w", err)
	}
	monCfg := monitor.Config{
		Threshold:  cfg.DriftThreshold,
		Hysteresis: cfg.Hysteresis,
		Cooldown:   cfg.Cooldown,
		MinShare:   cfg.MinShare,
		MinSamples: max(1, cfg.Window/2),
	}
	return &Coordinator{
		monCfg:     monCfg,
		auth:       users,
		standby:    cfg.Standby,
		lastViewer: time.Now(),
		cfg:        cfg,
		adaptive0:  cfg.Adaptive,
		stealing0:  cfg.WorkStealing,
		stealing:   cfg.WorkStealing,
		log:        log,
		det:        detector.Config{Heartbeat: cfg.Heartbeat, SuspectAfter: cfg.SuspectAfter, DeadAfter: cfg.DeadAfter},
		rec:        rec,
		minSamples: max(1, cfg.Window/2),
		workers:    map[uint32]*worker{},
		ratios:     map[uint32]float64{},
		mon:        monitor.New(monCfg),
		jobs:       map[uint64]*job{},
		probes:     map[uint64]*probe{},
	}, nil
}

// redacted returns cfg with its secrets masked, for config.json: that file
// can be downloaded from the dashboard by anyone.
func redacted(cfg config.Coordinator) config.Coordinator {
	for _, tok := range []*string{&cfg.AdminToken, &cfg.JoinToken, &cfg.InviteCode} {
		if *tok != "" {
			*tok = "(set)"
		}
	}
	return cfg
}

// Events returns up to n of the most recent events, oldest first.
func (c *Coordinator) Events(n int) []eventlog.Event { return c.rec.Recent(n) }

// Jobs returns up to n of the most recently finished jobs, oldest first.
func (c *Coordinator) Jobs(n int) []eventlog.Job { return c.rec.RecentJobs(n) }

// ResultsDir is where this coordinator currently writes its CSV metrics
// (a fresh Start moves it).
func (c *Coordinator) ResultsDir() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cfg.ResultsDir
}

// Announce records an event that does not come from the cluster itself,
// such as showcase narration.
func (c *Coordinator) Announce(typ, details string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rec.Event(typ, "", c.epoch, details)
}

// SetAdaptive switches drift-based re-sharding on or off while running.
func (c *Coordinator) SetAdaptive(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg.Adaptive == on {
		return
	}
	c.cfg.Adaptive = on
	c.mon.ResetStreak()
	c.rec.Event(eventlog.Mode, "", c.epoch, fmt.Sprintf("adaptive=%v", on))
	c.log.Info("mode changed", "adaptive", on)
}

// Reset heals every connected worker, forgets throughput measurements,
// restores the plan from declared speeds and the configured mode.
func (c *Coordinator) Reset() {
	c.mu.Lock()
	var open []*worker
	for _, w := range c.workers {
		if w.open() {
			open = append(open, w)
		}
	}
	c.mu.Unlock()
	heal := &pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Control{Control: &pb.WorkerControl{Action: pb.WorkerControl_HEAL}}}
	for _, w := range open {
		w.enqueue(heal)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.Adaptive, c.stealing = c.adaptive0, c.stealing0
	weights := map[uint32]float64{}
	for _, w := range c.workers {
		w.window = metrics.NewWindow(c.cfg.Window)
		w.drift, w.actual = 0, 0
		if w.state == pb.WorkerState_ALIVE {
			weights[w.id] = w.speed
		}
	}
	c.mon.ResetStreak()
	c.rec.Event(eventlog.Reset, "", c.epoch, fmt.Sprintf("healed %d workers; adaptive=%v", len(open), c.cfg.Adaptive))
	c.applyRatiosLocked(monitor.ApplyFloor(weights, c.cfg.MinShare), "RESET")
}

// SetBeforeLifecycle registers f to run before Start and Standby.
func (c *Coordinator) SetBeforeLifecycle(f func()) { c.beforeLifecycle = f }

// Touch records that someone is watching the dashboard (see IdleStandby).
func (c *Coordinator) Touch() {
	c.mu.Lock()
	c.lastViewer = time.Now()
	c.mu.Unlock()
}

// Start begins a fresh run: in-flight jobs end, the registry, plan epoch and
// counters reset to zero, the recorder starts a new results directory, and
// every worker session is closed so the workers reconnect and rejoin (epochs
// 1, 2, …). It also ends standby.
func (c *Coordinator) Start() error {
	if c.beforeLifecycle != nil {
		c.beforeLifecycle()
	}
	c.mu.Lock()
	dir := filepath.Join(filepath.Dir(c.cfg.ResultsDir), time.Now().Format("20060102-150405"))
	for _, j := range c.jobs {
		j.finishLocked(errors.New("cluster restarted"))
	}
	old := c.workers
	c.workers, c.ratios = map[uint32]*worker{}, map[uint32]float64{}
	c.epoch, c.jobsCompleted, c.nextJobID, c.nextWorkerID = 0, 0, 0, 0
	c.steals, c.stealLogged = stealTally{}, time.Time{}
	c.lastJob = nil
	c.run++
	c.cfg.Adaptive, c.cfg.ResultsDir = c.adaptive0, dir
	c.stealing = c.stealing0
	c.mon = monitor.New(c.monCfg)
	c.standby, c.lastViewer = false, time.Now()
	if err := c.rec.Restart(dir, redacted(c.cfg)); err != nil {
		c.mu.Unlock()
		return fmt.Errorf("new results directory: %w", err)
	}
	// Only the folder name: the full path is a host detail visitors need not see.
	c.rec.Event(eventlog.Start, "", 0, "fresh run; results in "+filepath.Base(dir))
	c.log.Info("fresh run started", "results", dir)
	c.mu.Unlock()
	for _, w := range old {
		w.close()
	}
	return nil
}

// Standby stops running jobs until the next Start; workers stay connected.
func (c *Coordinator) Standby(reason string) {
	if c.beforeLifecycle != nil {
		c.beforeLifecycle()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.standby {
		return
	}
	c.standby = true
	c.rec.Event(eventlog.Standby, "", c.epoch, reason)
	c.log.Info("standby", "reason", reason)
}

// History returns the per-second samples behind the dashboard's charts.
func (c *Coordinator) History() []eventlog.Sample { return c.rec.Samples() }

// historySeconds is how much per-second history the dashboard can show.
const historySeconds = 180

// sample records one second of chart history.
func (c *Coordinator) sample(now time.Time) {
	c.mu.Lock()
	ips := map[string]float64{}
	for _, w := range c.workers {
		if w.state == pb.WorkerState_ALIVE && w.window.Len() > 0 {
			ips[w.name] = w.window.Mean()
		}
	}
	c.mu.Unlock()
	c.rec.Sample(now, ips, historySeconds)
}

func (c *Coordinator) register(h *pb.Hello, host string) *worker {
	c.mu.Lock()
	now := time.Now()
	w := &worker{
		name:     h.Name,
		host:     host,
		cores:    h.Cores,
		speed:    h.SpeedScore,
		measured: h.SpeedMeasured,
		joined:   now,
		state:    pb.WorkerState_ALIVE,
		status:   detector.Status{LastSeen: now},
		window:   metrics.NewWindow(c.cfg.Window),
		send:     make(chan *pb.CoordinatorMessage, 64),
		done:     make(chan struct{}),
	}
	c.nextWorkerID++
	w.id = c.nextWorkerID
	c.workers[w.id] = w

	// A same-name entry is a previous session of this worker (a rejoin after a
	// crash, or a reconnect the detector has not noticed yet). Its unfinished
	// chunks move to the live workers, which now include the new session.
	var sends []outgoing
	for _, old := range c.workers {
		if old != w && old.name == h.Name {
			if old.state == pb.WorkerState_ALIVE {
				sends = append(sends, c.reassignWorkerLocked(old, "replaced by reconnect")...)
			}
			old.close()
			delete(c.workers, old.id)
		}
	}
	c.log.Info("worker joined", "worker", w.name, "id", w.id, "host", host, "speed", w.speed, "cores", w.cores)
	c.rec.Event(eventlog.WorkerJoined, w.name, c.epoch, fmt.Sprintf("id=%d host=%s speed=%g cores=%d", w.id, host, w.speed, w.cores))
	c.replanLocked("WORKER_JOINED")
	c.mu.Unlock()
	c.dispatch(sends)
	return w
}

// sessionEnded handles a stream that ended on the worker's side: a clean
// close is a graceful leave (DEAD at once), anything else a lost connection
// (SUSPECTED until it reconnects or the detector declares it DEAD).
func (c *Coordinator) sessionEnded(w *worker, graceful bool) {
	c.mu.Lock()
	if c.workers[w.id] != w || w.state == pb.WorkerState_DEAD {
		c.mu.Unlock()
		return
	}
	w.close()
	var sends []outgoing
	if graceful {
		sends = c.setStateLocked(w, pb.WorkerState_DEAD, "left")
	} else {
		w.status.Disconnected, w.status.DisconnectedAt = true, time.Now()
		sends = c.setStateLocked(w, pb.WorkerState_SUSPECTED, "connection lost")
	}
	c.mu.Unlock()
	c.dispatch(sends)
}

// setStateLocked moves w to state s, records the event, moves its unfinished
// chunks when it stops being ALIVE and re-plans. It returns the chunk
// messages to send once the lock is released.
func (c *Coordinator) setStateLocked(w *worker, s pb.WorkerState, why string) []outgoing {
	prev := w.state
	if prev == s {
		return nil
	}
	w.state = s
	var sends []outgoing
	if prev == pb.WorkerState_ALIVE {
		sends = c.reassignWorkerLocked(w, why)
	}
	switch s {
	case pb.WorkerState_SUSPECTED:
		c.rec.Event(eventlog.Suspected, w.name, c.epoch, why)
		c.log.Warn("worker suspected", "worker", w.name, "why", why)
	case pb.WorkerState_DEAD:
		typ := eventlog.Dead
		if why == "left" {
			typ = eventlog.WorkerLeft
		}
		c.rec.Event(typ, w.name, c.epoch, why)
		c.log.Warn("worker dead", "worker", w.name, "why", why)
		// A hung worker keeps its (silent) stream: it gets no work while DEAD,
		// and if its heartbeats resume it recovers on the same session. Closing
		// the stream would make a merely frozen process reconnect and flap.
	case pb.WorkerState_ALIVE:
		c.rec.Event(eventlog.Recovered, w.name, c.epoch, why)
		c.log.Info("worker recovered", "worker", w.name)
	}
	// Leaving or (re)entering ALIVE changes the plan; SUSPECTED → DEAD does not.
	if prev == pb.WorkerState_ALIVE || s == pb.WorkerState_ALIVE {
		c.replanLocked(eventTypeFor(s, why))
	}
	return sends
}

func eventTypeFor(s pb.WorkerState, why string) string {
	switch {
	case s == pb.WorkerState_ALIVE:
		return eventlog.Recovered
	case s == pb.WorkerState_DEAD && why == "left":
		return eventlog.WorkerLeft
	default:
		return s.String()
	}
}

// liveLocked returns the ALIVE workers ordered by id.
func (c *Coordinator) liveLocked() []*worker {
	live := make([]*worker, 0, len(c.workers))
	for _, w := range c.workers {
		if w.state == pb.WorkerState_ALIVE {
			live = append(live, w)
		}
	}
	sort.Slice(live, func(i, j int) bool { return live[i].id < live[j].id })
	return live
}

// throughputLocked is a worker's measured throughput, or — before it has
// enough samples — its declared speed scaled to the cluster's measured rate.
// The second result reports whether the value was measured.
func (c *Coordinator) throughputLocked(w *worker) (float64, bool) {
	if w.window.Len() >= c.minSamples {
		return w.window.Mean(), true
	}
	var sumT, sumS float64
	for _, o := range c.workers {
		if o.state == pb.WorkerState_ALIVE && o.window.Len() >= c.minSamples {
			sumT += o.window.Mean()
			sumS += o.speed
		}
	}
	if sumS == 0 {
		return 0, false
	}
	return w.speed * sumT / sumS, false
}

// replanLocked recomputes the ratios after a membership change. The static
// baseline uses declared speeds; adaptive mode uses measured throughput where
// it is known. Membership changes skip hysteresis and cooldown.
func (c *Coordinator) replanLocked(reason string) {
	live := c.liveLocked()
	weights := make(map[uint32]float64, len(live))
	for _, w := range live {
		weights[w.id] = w.speed
	}
	if c.cfg.Adaptive {
		// Once anything has been measured, every worker gets a value in
		// items/s (measured or scaled), so the units never mix; before that,
		// throughputLocked returns 0 and the declared speeds stand.
		for _, w := range live {
			if t, _ := c.throughputLocked(w); t > 0 {
				weights[w.id] = t
			}
		}
	}
	c.mon.ResetStreak()
	c.applyRatiosLocked(monitor.ApplyFloor(weights, c.cfg.MinShare), reason)
}

// applyRatiosLocked installs new ratios, starts a new plan epoch and records
// a RESHARD event listing every live worker's old → new share.
func (c *Coordinator) applyRatiosLocked(ratios map[uint32]float64, reason string) {
	old := c.ratios
	c.ratios = ratios
	c.epoch++
	var parts []string
	attrs := []any{"epoch", c.epoch, "reason", reason}
	for _, w := range c.liveLocked() {
		part := fmt.Sprintf("%s:%.1f→%.1f", w.name, 100*old[w.id], 100*ratios[w.id])
		if reason == "DRIFT" {
			part += fmt.Sprintf("(drift %.2f)", w.drift)
		}
		parts = append(parts, part)
		attrs = append(attrs, w.name, pct(ratios[w.id]))
	}
	c.rec.Event(eventlog.Reshard, "", c.epoch, "reason="+reason+" "+strings.Join(parts, " "))
	c.log.Info("re-plan", attrs...)
}

func (c *Coordinator) heartbeat(w *worker) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.status.LastSeen = time.Now()
}

// supervise runs the failure detector over every session and reassigns
// chunks whose deadline has passed.
func (c *Coordinator) supervise(now time.Time) {
	c.mu.Lock()
	var sends []outgoing
	ws := make([]*worker, 0, len(c.workers))
	for _, w := range c.workers {
		ws = append(ws, w)
	}
	sort.Slice(ws, func(i, j int) bool { return ws[i].id < ws[j].id })
	for _, w := range ws {
		if w.state == pb.WorkerState_DEAD && !w.open() {
			continue
		}
		if s := c.det.Evaluate(now, w.status); s != w.state {
			why := "missed heartbeats"
			switch {
			case w.status.Disconnected:
				why = "did not reconnect"
			case s == pb.WorkerState_ALIVE:
				why = "heartbeats resumed"
			case w.state == pb.WorkerState_DEAD:
				continue // still silent: stays DEAD rather than going back to SUSPECTED
			}
			sends = append(sends, c.setStateLocked(w, s, why)...)
		}
	}
	c.expireStealsLocked(now)
	c.flushStealsLocked(now)
	for _, j := range c.jobs {
		for key, p := range j.pending {
			if now.After(p.deadline) {
				sends = append(sends, c.reassignChunkLocked(j, key, p, "deadline missed")...)
			}
		}
	}
	idle := c.cfg.IdleStandby > 0 && !c.standby && now.Sub(c.lastViewer) > c.cfg.IdleStandby
	c.mu.Unlock()
	c.dispatch(sends)
	if idle {
		c.Standby(fmt.Sprintf("nobody viewed the dashboard for %v", c.cfg.IdleStandby))
	}
}

// checkDrift compares measured and assigned shares, records throughput.csv
// and, in adaptive mode, re-shards when the monitor says so.
func (c *Coordinator) checkDrift(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.standby {
		return // no jobs, so nothing is being measured
	}
	live := c.liveLocked()
	in := make([]monitor.Input, len(live))
	for i, w := range live {
		in[i] = monitor.Input{ID: w.id, Assigned: c.ratios[w.id], Throughput: w.window.Mean(), Samples: w.window.Len()}
	}
	d := c.mon.Check(now, in)

	var rows []eventlog.ThroughputRow
	for _, w := range c.sortedLocked() {
		w.drift, w.actual = d.Drift[w.id], d.Actual[w.id]
		if w.state == pb.WorkerState_DEAD {
			continue
		}
		rows = append(rows, eventlog.ThroughputRow{
			Worker:    w.name,
			State:     w.state.String(),
			ItemsPerS: w.window.Mean(),
			Assigned:  c.ratios[w.id],
			Actual:    w.actual,
			Drift:     w.drift,
		})
	}
	c.rec.Throughput(rows)
	if d.Reshard && c.cfg.Adaptive {
		c.applyRatiosLocked(d.NewRatios, "DRIFT")
	}
}

func (c *Coordinator) sortedLocked() []*worker {
	ws := make([]*worker, 0, len(c.workers))
	for _, w := range c.workers {
		ws = append(ws, w)
	}
	sort.Slice(ws, func(i, j int) bool { return ws[i].id < ws[j].id })
	return ws
}

// State returns a snapshot of the cluster for GetState and the dashboard.
func (c *Coordinator) State() *pb.ClusterState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := &pb.ClusterState{
		PlanEpoch:     c.epoch,
		JobsCompleted: c.jobsCompleted,
		Adaptive:      c.cfg.Adaptive,
		WorkStealing:  c.stealing,
		Standby:       c.standby,
	}
	for _, w := range c.sortedLocked() {
		st.Workers = append(st.Workers, &pb.WorkerInfo{
			WorkerId:      w.id,
			Name:          w.name,
			Host:          w.host,
			State:         w.state,
			SpeedScore:    w.speed,
			AssignedRatio: c.ratios[w.id],
			ActualRatio:   w.actual,
			ItemsPerS:     w.window.Mean(),
			Drift:         w.drift,
			Cores:         w.cores,
			SpeedMeasured: w.measured,
		})
	}
	return st
}

func pct(r float64) float64 { return float64(int(r*1000+0.5)) / 10 }
