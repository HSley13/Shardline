package coordinator

import (
	"context"
	"errors"
	"time"

	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
)

// probeBit marks probe ids, so they never collide with job ids.
const probeBit = 1 << 63

// probeTimeout bounds how long Classify waits for a silent (e.g. frozen) worker.
const probeTimeout = 3 * time.Second

// Answer is one worker's prediction for an image sent by Classify.
type Answer struct {
	Worker      string  `json:"worker"`
	Digit       int     `json:"digit"` // -1: no answer within probeTimeout
	ComputeMs   float64 `json:"computeMs"`
	RoundTripMs float64 `json:"roundTripMs"`
}

// probe is one image sent to every alive worker at once. Guarded by
// Coordinator.mu.
type probe struct {
	sent    map[uint32]time.Time // by worker id
	names   map[uint32]string
	answers map[uint32]Answer
	done    chan struct{} // closed when every worker has answered
}

// Classify sends one 8×8 image (64 pixels, 0–16) to every alive worker and
// returns each one's prediction. Every worker runs the same model, so the
// answers must agree; how long each took shows the machines' speeds.
func (c *Coordinator) Classify(ctx context.Context, img []byte) ([]Answer, error) {
	if len(img) != kernel.Digits.Dim() {
		return nil, errors.New("an image has 64 pixels")
	}
	for _, v := range img {
		if v > 16 {
			return nil, errors.New("pixel values must be 0–16")
		}
	}
	c.mu.Lock()
	c.nextProbe++
	id := probeBit | c.nextProbe
	pr := &probe{sent: map[uint32]time.Time{}, names: map[uint32]string{}, answers: map[uint32]Answer{}, done: make(chan struct{})}
	var targets []*worker
	for _, w := range c.liveLocked() {
		targets = append(targets, w)
		pr.names[w.id] = w.name
	}
	if len(targets) == 0 {
		c.mu.Unlock()
		return nil, errors.New("no live workers")
	}
	c.probes[id] = pr
	epoch := c.epoch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.probes, id)
		c.mu.Unlock()
	}()

	for _, w := range targets {
		c.mu.Lock()
		pr.sent[w.id] = time.Now()
		c.mu.Unlock()
		w.enqueue(&pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Chunk{Chunk: &pb.Chunk{
			JobId: id, PlanEpoch: epoch, Begin: 0, End: 1, Image: img,
		}}})
	}
	select {
	case <-pr.done:
	case <-time.After(probeTimeout):
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Answer, 0, len(targets))
	for _, w := range targets {
		a, ok := pr.answers[w.id]
		if !ok {
			a = Answer{Worker: pr.names[w.id], Digit: -1}
		}
		out = append(out, a)
	}
	return out, nil
}

// deliverProbeLocked records a worker's answer to a probe.
func (c *Coordinator) deliverProbeLocked(w *worker, r *pb.ChunkResult) {
	pr := c.probes[r.JobId]
	if pr == nil || len(r.Checksums) != 1 {
		return
	}
	sent, ok := pr.sent[w.id]
	if !ok {
		return
	}
	if _, dup := pr.answers[w.id]; dup {
		return
	}
	pr.answers[w.id] = Answer{Worker: w.name, Digit: int(r.Checksums[0]), ComputeMs: r.ComputeMs, RoundTripMs: msSince(sent)}
	if len(pr.answers) == len(pr.names) {
		close(pr.done)
	}
}

// ClassifyImage is Classify for the dashboard.
func (c *Coordinator) ClassifyImage(ctx context.Context, img []byte) (any, error) {
	return c.Classify(ctx, img)
}
