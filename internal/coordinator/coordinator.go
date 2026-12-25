// Package coordinator implements the Shardline coordinator: the worker
// registry, the shard plan, job dispatch and result assembly.
package coordinator

import (
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/scheduler"
)

type Coordinator struct {
	pb.UnimplementedCoordinatorServer

	cfg config.Coordinator
	log *slog.Logger

	// mu guards everything below and the mutable fields of each worker.
	mu            sync.Mutex
	workers       map[uint32]*worker // current sessions by worker id
	nextWorkerID  uint32
	epoch         uint64             // incremented on every re-plan
	ratios        map[uint32]float64 // assigned shard ratio per live worker
	jobs          map[uint64]*job
	nextJobID     uint64
	jobsCompleted uint64
}

// worker is one Connect session. A worker that reconnects gets a new session
// and a new id; the old session, if still registered, is replaced.
type worker struct {
	id     uint32
	name   string
	host   string
	cores  uint32
	speed  float64 // declared speed_score
	joined time.Time

	// Guarded by Coordinator.mu.
	state     pb.WorkerState
	lastSeen  time.Time
	itemsPerS float64 // most recent throughput sample

	send      chan *pb.CoordinatorMessage // drained by the session's sender goroutine
	done      chan struct{}               // closed when the session ends or is replaced
	closeOnce sync.Once
}

func (w *worker) close() { w.closeOnce.Do(func() { close(w.done) }) }

// enqueue queues m for the worker's stream; false if the session has ended.
func (w *worker) enqueue(m *pb.CoordinatorMessage) bool {
	select {
	case w.send <- m:
		return true
	case <-w.done:
		return false
	}
}

func New(cfg config.Coordinator, log *slog.Logger) *Coordinator {
	return &Coordinator{
		cfg:     cfg,
		log:     log,
		workers: map[uint32]*worker{},
		ratios:  map[uint32]float64{},
		jobs:    map[uint64]*job{},
	}
}

func (c *Coordinator) register(h *pb.Hello, host string) *worker {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, old := range c.workers {
		if old.name == h.Name {
			c.log.Info("replacing stale session", "worker", old.name, "old_id", old.id)
			c.removeLocked(old, "replaced")
		}
	}
	c.nextWorkerID++
	now := time.Now()
	w := &worker{
		id:       c.nextWorkerID,
		name:     h.Name,
		host:     host,
		cores:    h.Cores,
		speed:    h.SpeedScore,
		joined:   now,
		state:    pb.WorkerState_ALIVE,
		lastSeen: now,
		send:     make(chan *pb.CoordinatorMessage, 64),
		done:     make(chan struct{}),
	}
	c.workers[w.id] = w
	c.log.Info("worker joined", "worker", w.name, "id", w.id, "host", host, "speed", w.speed, "cores", w.cores)
	c.replanLocked("WORKER_JOINED")
	return w
}

func (c *Coordinator) unregister(w *worker, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.removeLocked(w, reason)
}

func (c *Coordinator) removeLocked(w *worker, reason string) {
	if c.workers[w.id] != w {
		return
	}
	delete(c.workers, w.id)
	w.close()
	c.log.Info("worker left", "worker", w.name, "id", w.id, "reason", reason)
	c.workerLostLocked(w)
	c.replanLocked(reason)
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

// replanLocked recomputes shard ratios from the declared speed scores of the
// live workers and starts a new plan epoch.
func (c *Coordinator) replanLocked(reason string) {
	live := c.liveLocked()
	speeds := make([]float64, len(live))
	for i, w := range live {
		speeds[i] = w.speed
	}
	ratios := scheduler.Normalize(speeds)
	c.ratios = make(map[uint32]float64, len(live))
	attrs := []any{"epoch", c.epoch + 1, "reason", reason}
	for i, w := range live {
		c.ratios[w.id] = ratios[i]
		attrs = append(attrs, w.name, roundPct(ratios[i]))
	}
	c.epoch++
	c.log.Info("re-plan", attrs...)
}

func (c *Coordinator) heartbeat(w *worker, hb *pb.Heartbeat) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.lastSeen = time.Now()
	if hb.RecentItemsPerS > 0 {
		w.itemsPerS = hb.RecentItemsPerS
	}
}

// State returns a snapshot of the cluster for GetState and the dashboard.
func (c *Coordinator) State() *pb.ClusterState {
	c.mu.Lock()
	defer c.mu.Unlock()
	ws := make([]*worker, 0, len(c.workers))
	var total float64
	for _, w := range c.workers {
		ws = append(ws, w)
		if w.state == pb.WorkerState_ALIVE {
			total += w.itemsPerS
		}
	}
	sort.Slice(ws, func(i, j int) bool { return ws[i].id < ws[j].id })
	st := &pb.ClusterState{
		PlanEpoch:     c.epoch,
		JobsCompleted: c.jobsCompleted,
		Adaptive:      c.cfg.Adaptive,
	}
	for _, w := range ws {
		info := &pb.WorkerInfo{
			WorkerId:      w.id,
			Name:          w.name,
			Host:          w.host,
			State:         w.state,
			SpeedScore:    w.speed,
			AssignedRatio: c.ratios[w.id],
			ItemsPerS:     w.itemsPerS,
			Cores:         w.cores,
		}
		if total > 0 && w.state == pb.WorkerState_ALIVE {
			info.ActualRatio = w.itemsPerS / total
		}
		st.Workers = append(st.Workers, info)
	}
	return st
}

func roundPct(r float64) float64 { return float64(int(r*1000+0.5)) / 10 }
