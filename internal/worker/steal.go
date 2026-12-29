package worker

import (
	"math"
	"sync"
	"time"

	"github.com/HSley13/shardline/internal/pb"
)

const (
	// stealBlock is how many items a worker computes between looks at its
	// range's end, which a steal can move: the most it can run past a cut.
	stealBlock = 4
	// minGive is the fewest items worth giving away: less is not worth a round trip.
	minGive = 8
)

type rangeKey struct {
	job            uint64
	chunk, attempt uint32
}

// activeRange is a range this worker holds, queued or running. A steal moves
// end down to an item not yet started. The result is sent with mu held, and
// so is a StealReply, so a reply always reaches the coordinator before the
// result of the range it shortened.
type activeRange struct {
	mu       sync.Mutex
	next     uint32 // first item not yet started
	end      uint32
	done     bool      // result sent
	started  time.Time // first block claimed
	computed uint32    // items finished, for the live pace
}

// claim returns the next block to compute, or ok=false when the range is done.
func (a *activeRange) claim() (lo, hi uint32, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.next >= a.end {
		return 0, 0, false
	}
	if a.started.IsZero() {
		a.started = time.Now()
	}
	lo, hi = a.next, min(a.next+stealBlock, a.end)
	a.next = hi
	return lo, hi, true
}

// finished records n more items computed.
func (a *activeRange) finished(n uint32) {
	a.mu.Lock()
	a.computed += n
	a.mu.Unlock()
}

// keepFor is the fraction of the items not yet started that this worker
// keeps: split by its live pace on this range against the thief's rate when
// both are known, so the two finish together, and the coordinator's keep
// otherwise. Called with a.mu held.
func (a *activeRange) keepFor(s *pb.Steal) float64 {
	if s.ThiefRate > 0 && a.computed > 0 {
		if secs := time.Since(a.started).Seconds(); secs > 0 {
			pace := float64(a.computed) / secs
			return pace / (pace + s.ThiefRate)
		}
	}
	return s.Keep
}

type ranges struct {
	mu sync.Mutex
	m  map[rangeKey]*activeRange
}

func (r *ranges) add(ch *pb.Chunk) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[rangeKey]*activeRange{}
	}
	r.m[rangeKey{ch.JobId, ch.ChunkId, ch.Attempt}] = &activeRange{next: ch.Begin, end: ch.End}
}

func (r *ranges) get(k rangeKey) *activeRange {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.m[k]
}

func (r *ranges) remove(k rangeKey) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.m, k)
}

// steal answers a coordinator's request to give up the tail of a range. A
// frozen (hung) worker answers nothing, like for everything else.
func (w *Worker) steal(s *pb.Steal, send func(*pb.WorkerMessage)) {
	if w.isFrozen() {
		return
	}
	a := w.ranges.get(rangeKey{s.JobId, s.ChunkId, s.Attempt})
	if a == nil {
		return // already finished: its result is on the way
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if f := a.keepFor(s); !a.done && f >= 0 && f < 1 && a.next < a.end {
		// Rounded down: the block in progress already keeps the worker busy.
		keep := uint32(math.Floor(float64(a.end-a.next) * f))
		if a.end-(a.next+keep) >= minGive {
			a.end = a.next + keep
		}
	}
	send(&pb.WorkerMessage{Msg: &pb.WorkerMessage_StealReply{StealReply: &pb.StealReply{
		JobId: s.JobId, ChunkId: s.ChunkId, Attempt: s.Attempt, NewEnd: a.end,
	}}})
}
