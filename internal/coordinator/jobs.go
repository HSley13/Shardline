package coordinator

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/assembler"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/scheduler"
)

const maxItems = 1_000_000

type chunkKey struct{ chunk, attempt uint32 }

type pendingChunk struct {
	w          *worker
	begin, end uint32
	sent       time.Time
}

type job struct {
	id    uint64
	seed  uint64
	epoch uint64
	start time.Time

	// Guarded by Coordinator.mu.
	asm      *assembler.Assembler
	pending  map[chunkKey]*pendingChunk
	timings  []*pb.ChunkTiming
	finished bool
	err      error
	done     chan struct{} // closed by finishLocked
}

func (j *job) finishLocked(err error) {
	if j.finished {
		return
	}
	j.finished, j.err = true, err
	close(j.done)
}

type outgoing struct {
	w   *worker
	msg *pb.CoordinatorMessage
}

// SubmitJob splits a job over the live workers by the current plan, waits for
// every chunk and returns the assembled result.
func (c *Coordinator) SubmitJob(ctx context.Context, req *pb.JobRequest) (*pb.JobResult, error) {
	n := int(req.NumItems)
	if n < 1 || n > maxItems {
		return nil, status.Errorf(codes.InvalidArgument, "num_items must be in [1, %d]", maxItems)
	}
	j, sends, err := c.startJob(req)
	if err != nil {
		return nil, err
	}
	// Sent outside the lock. If a worker has gone in the meantime, its removal
	// already handled this job's chunks.
	for _, s := range sends {
		s.w.enqueue(s.msg)
	}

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
	timings := j.timings
	c.mu.Unlock()
	if j.err != nil {
		return nil, status.Error(codes.Aborted, j.err.Error())
	}
	return &pb.JobResult{
		JobId:     j.id,
		Checksums: j.asm.Result(),
		PlanEpoch: j.epoch,
		Timings:   timings,
		LatencyMs: msSince(j.start),
	}, nil
}

func (c *Coordinator) startJob(req *pb.JobRequest) (*job, []outgoing, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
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
	now := time.Now()
	j := &job{
		id:      c.nextJobID,
		seed:    req.JobSeed,
		epoch:   c.epoch,
		start:   now,
		asm:     assembler.New(n),
		pending: map[chunkKey]*pendingChunk{},
		done:    make(chan struct{}),
	}
	var payload []byte
	if req.PayloadBytes > 0 {
		payload = make([]byte, req.PayloadBytes)
	}
	var sends []outgoing
	for i, w := range live {
		r := ranges[i]
		if r.Len() == 0 {
			continue
		}
		id := uint32(i)
		j.pending[chunkKey{id, 0}] = &pendingChunk{w: w, begin: r.Begin, end: r.End, sent: now}
		sends = append(sends, outgoing{w, &pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Chunk{Chunk: &pb.Chunk{
			JobId:     j.id,
			ChunkId:   id,
			PlanEpoch: j.epoch,
			JobSeed:   j.seed,
			Begin:     r.Begin,
			End:       r.End,
			Payload:   payload,
		}}}})
	}
	c.jobs[j.id] = j
	return j, sends, nil
}

// deliver records a chunk result. Results for finished jobs, for chunks that
// are no longer pending from this worker (stale attempts) or with the wrong
// shape are dropped.
func (c *Coordinator) deliver(w *worker, r *pb.ChunkResult) {
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[r.JobId]
	if j == nil || j.finished {
		return
	}
	key := chunkKey{r.ChunkId, r.Attempt}
	p := j.pending[key]
	if p == nil || p.w != w || r.Begin != p.begin || r.End != p.end || len(r.Checksums) != int(p.end-p.begin) {
		c.log.Debug("dropping stale or malformed result", "worker", w.name, "job", r.JobId, "chunk", r.ChunkId, "attempt", r.Attempt)
		return
	}
	delete(j.pending, key)
	if _, err := j.asm.Add(p.begin, r.Checksums); err != nil {
		j.finishLocked(err)
		return
	}
	items := float64(p.end - p.begin)
	if r.ComputeMs > 0 {
		w.itemsPerS = items / (r.ComputeMs / 1000)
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
	}
}

// workerLostLocked handles the chunks of a worker whose session ended. For
// now the affected jobs fail; reassigning their chunks comes with the failure
// detector.
func (c *Coordinator) workerLostLocked(w *worker) {
	for _, j := range c.jobs {
		for _, p := range j.pending {
			if p.w == w {
				j.finishLocked(fmt.Errorf("worker %s left during job %d", w.name, j.id))
				break
			}
		}
	}
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }
