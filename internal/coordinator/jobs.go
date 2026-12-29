package coordinator

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/assembler"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/scheduler"
)

const (
	maxItems = 1_000_000
	// A chunk may take deadlineFactor × its expected time plus deadlineSlack
	// before it is reassigned. The factor leaves room for a 3× slowdown that
	// the throughput window has not seen yet.
	deadlineFactor = 5
	deadlineSlack  = time.Second
	// Used while nothing has been measured yet.
	unknownDeadline = 30 * time.Second
)

type chunkKey struct{ chunk, attempt uint32 }

type pendingChunk struct {
	w          *worker
	begin, end uint32
	sent       time.Time
	deadline   time.Time
	stealTo    *worker   // a steal request is in flight for this worker
	stealAt    time.Time // when it was sent
}

type job struct {
	id      uint64
	seed    uint64
	epoch   uint64
	run     uint64 // Coordinator.run when the job started
	start   time.Time
	payload []byte

	// Guarded by Coordinator.mu.
	asm        *assembler.Assembler
	pending    map[chunkKey]*pendingChunk
	nextChunk  uint32
	reassigned uint32
	stolen     uint32            // ranges taken over by idle workers
	stolenFrom map[string]uint32 // items taken over, by victim (summarized in one event)
	waiting    map[*worker]bool  // idle workers waiting for a steal request in flight
	timings    []*pb.ChunkTiming
	finished   bool
	err        error
	done       chan struct{} // closed by finishLocked
}

func (j *job) finishLocked(err error) {
	if j.finished {
		return
	}
	j.finished, j.err = true, err
	close(j.done)
}

type outgoing struct {
	w     *worker
	jobID uint64
	key   chunkKey
	msg   *pb.CoordinatorMessage
}

// SubmitJob splits a job over the live workers by the current plan, waits for
// every chunk (reassigning lost ones) and returns the assembled result.
func (c *Coordinator) SubmitJob(ctx context.Context, req *pb.JobRequest) (*pb.JobResult, error) {
	n := int(req.NumItems)
	if n < 1 || n > maxItems {
		return nil, status.Errorf(codes.InvalidArgument, "num_items must be in [1, %d]", maxItems)
	}
	j, sends, err := c.startJob(req)
	if err != nil {
		return nil, err
	}
	c.dispatch(sends)

	select {
	case <-j.done:
	case <-ctx.Done():
		c.mu.Lock()
		j.finishLocked(ctx.Err())
		delete(c.jobs, j.id)
		c.mu.Unlock()
		return nil, status.FromContextError(ctx.Err()).Err()
	}

	c.mu.Lock()
	delete(c.jobs, j.id)
	timings, reassigned := j.timings, j.reassigned
	if j.stolen > 0 && j.run == c.run {
		c.rec.Event(eventlog.Steal, "", j.epoch, stealSummary(j))
	}
	stale := j.run != c.run
	c.mu.Unlock()
	latency := msSince(j.start)
	var accuracy float64
	if j.err == nil {
		accuracy = kernel.Accuracy(j.seed, j.asm.Result())
	}
	// A job cut off by a fresh start belongs to the old run, not the new one.
	if !stale {
		c.rec.Job(eventlog.Job{UnixMs: time.Now().UnixMilli(), ID: j.id, LatencyMs: latency, Epoch: j.epoch, Reassigned: reassigned, OK: j.err == nil, Accuracy: accuracy})
	}
	if j.err != nil {
		return nil, status.Error(codes.Aborted, j.err.Error())
	}
	if !stale {
		c.mu.Lock()
		c.lastJob = &finishedJob{id: j.id, seed: j.seed, preds: j.asm.Result(), timings: timings}
		c.mu.Unlock()
	}
	return &pb.JobResult{
		JobId:            j.id,
		Checksums:        j.asm.Result(),
		PlanEpoch:        j.epoch,
		Timings:          timings,
		LatencyMs:        latency,
		ReassignedChunks: reassigned,
		Accuracy:         accuracy,
	}, nil
}

func (c *Coordinator) startJob(req *pb.JobRequest) (*job, []outgoing, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.standby {
		return nil, nil, status.Error(codes.Unavailable, "cluster is on standby; press Start on the dashboard")
	}
	live := c.liveLocked()
	if len(live) == 0 {
		return nil, nil, status.Error(codes.Unavailable, "no live workers")
	}
	ratios := make([]float64, len(live))
	for i, w := range live {
		ratios[i] = c.ratios[w.id]
	}
	n := int(req.NumItems)
	ranges := scheduler.Ranges(scheduler.Split(n, ratios, c.cfg.MinShare))

	c.nextJobID++
	j := &job{
		id:      c.nextJobID,
		seed:    req.JobSeed,
		epoch:   c.epoch,
		run:     c.run,
		start:   time.Now(),
		asm:     assembler.New(n),
		pending: map[chunkKey]*pendingChunk{},
		done:    make(chan struct{}),
	}
	if req.PayloadBytes > 0 {
		j.payload = make([]byte, req.PayloadBytes)
	}
	var sends []outgoing
	for i, w := range live {
		if r := ranges[i]; r.Len() > 0 {
			sends = append(sends, c.addChunkLocked(j, w, r.Begin, r.End, 0))
		}
	}
	c.jobs[j.id] = j
	return j, sends, nil
}

// addChunkLocked registers a pending chunk and returns the message for it.
func (c *Coordinator) addChunkLocked(j *job, w *worker, begin, end, attempt uint32) outgoing {
	key := chunkKey{j.nextChunk, attempt}
	j.nextChunk++
	now := time.Now()
	j.pending[key] = &pendingChunk{w: w, begin: begin, end: end, sent: now, deadline: now.Add(c.chunkBudgetLocked(w, end-begin))}
	return outgoing{w: w, jobID: j.id, key: key, msg: &pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Chunk{Chunk: &pb.Chunk{
		JobId:     j.id,
		ChunkId:   key.chunk,
		Attempt:   attempt,
		PlanEpoch: c.epoch,
		JobSeed:   j.seed,
		Begin:     begin,
		End:       end,
		Payload:   j.payload,
	}}}}
}

func (c *Coordinator) chunkBudgetLocked(w *worker, items uint32) time.Duration {
	t, _ := c.throughputLocked(w)
	if t <= 0 {
		return unknownDeadline
	}
	expected := time.Duration(float64(items) / t * float64(time.Second))
	return deadlineFactor*expected + deadlineSlack
}

// dispatch sends chunk messages outside the lock. A chunk that cannot be
// queued is expired, so the next supervision tick reassigns it.
func (c *Coordinator) dispatch(sends []outgoing) {
	var failed []outgoing
	for _, s := range sends {
		if !s.w.enqueue(s.msg) {
			failed = append(failed, s)
		}
	}
	if len(failed) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range failed {
		if j := c.jobs[s.jobID]; j != nil {
			if p := j.pending[s.key]; p != nil {
				p.deadline = time.Time{}
			}
		}
	}
}

// reassignWorkerLocked moves every unfinished chunk of w to the live workers.
func (c *Coordinator) reassignWorkerLocked(w *worker, why string) []outgoing {
	var sends []outgoing
	for _, j := range c.jobs {
		for key, p := range j.pending {
			if p.w == w {
				sends = append(sends, c.reassignChunkLocked(j, key, p, why)...)
			}
		}
	}
	return sends
}

// reassignChunkLocked splits a chunk's range over the live workers other than
// its current one, by their ratios. The old attempt stops being pending, so
// its result is dropped if it ever arrives (fencing).
func (c *Coordinator) reassignChunkLocked(j *job, key chunkKey, p *pendingChunk, why string) []outgoing {
	delete(j.pending, key)
	if j.finished {
		return nil
	}
	var live []*worker
	for _, w := range c.liveLocked() {
		if w != p.w {
			live = append(live, w)
		}
	}
	if len(live) == 0 {
		c.failJobLocked(j, fmt.Errorf("no live worker can take over items [%d, %d) from %s", p.begin, p.end, p.w.name))
		return nil
	}
	ratios := make([]float64, len(live))
	for i, w := range live {
		ratios[i] = c.ratios[w.id]
	}
	counts := scheduler.Split(int(p.end-p.begin), ratios, 0)
	var sends []outgoing
	var to []string
	begin := p.begin
	for i, w := range live {
		if counts[i] == 0 {
			continue
		}
		end := begin + uint32(counts[i])
		sends = append(sends, c.addChunkLocked(j, w, begin, end, key.attempt+1))
		to = append(to, fmt.Sprintf("%s[%d,%d)", w.name, begin, end))
		begin = end
	}
	j.reassigned++
	c.rec.Event(eventlog.Reassign, p.w.name, c.epoch, fmt.Sprintf("job=%d items=[%d,%d) why=%q to=%v", j.id, p.begin, p.end, why, to))
	c.log.Info("chunk reassigned", "job", j.id, "from", p.w.name, "begin", p.begin, "end", p.end, "why", why)
	return sends
}

func (c *Coordinator) failJobLocked(j *job, err error) {
	c.rec.Event(eventlog.JobFailed, "", c.epoch, fmt.Sprintf("job=%d %v", j.id, err))
	c.log.Warn("job failed", "job", j.id, "err", err)
	j.finishLocked(err)
}

// deliver records a chunk result. Results for finished jobs, for chunks that
// are no longer pending from this worker (superseded attempts) or with the
// wrong shape are dropped.
func (c *Coordinator) deliver(w *worker, r *pb.ChunkResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	w.status.LastSeen = time.Now()
	if r.JobId&probeBit != 0 {
		c.deliverProbeLocked(w, r)
		return
	}
	j := c.jobs[r.JobId]
	if j == nil || j.finished {
		return
	}
	key := chunkKey{r.ChunkId, r.Attempt}
	p := j.pending[key]
	if p == nil || p.w != w || r.Begin != p.begin || r.End != p.end || len(r.Checksums) != int(p.end-p.begin) {
		c.log.Debug("dropping superseded or malformed result", "worker", w.name, "job", r.JobId, "chunk", r.ChunkId, "attempt", r.Attempt)
		return
	}
	delete(j.pending, key)
	if _, err := j.asm.Add(p.begin, r.Checksums); err != nil {
		c.failJobLocked(j, err)
		return
	}
	if r.ComputeMs > 0 {
		w.window.Add(float64(p.end-p.begin) / (r.ComputeMs / 1000))
	}
	j.timings = append(j.timings, &pb.ChunkTiming{
		WorkerId:    w.id,
		WorkerName:  w.name,
		Begin:       p.begin,
		End:         p.end,
		Attempt:     r.Attempt,
		ComputeMs:   r.ComputeMs,
		RoundTripMs: msSince(p.sent),
	})
	if j.asm.Done() {
		c.jobsCompleted++
		j.finishLocked(nil)
		return
	}
	c.stealForLocked(j, w)
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }
