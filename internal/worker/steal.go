package worker

import (
	"math"
	"sync"

	"github.com/HSley13/shardline/internal/pb"
)

// stealBlock is how many items a worker computes between looks at its range's
// end, which a steal can move: the most it can run past a cut.
const stealBlock = 8

type rangeKey struct {
	job            uint64
	chunk, attempt uint32
}

// activeRange is a range this worker holds, queued or running. A steal moves
// end down to an item not yet started. The result is sent with mu held, and
// so is a StealReply, so a reply always reaches the coordinator before the
// result of the range it shortened.
type activeRange struct {
	mu   sync.Mutex
	next uint32 // first item not yet started
	end  uint32
	done bool // result sent
}

// claim returns the next block to compute, or ok=false when the range is done.
func (a *activeRange) claim() (lo, hi uint32, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.next >= a.end {
		return 0, 0, false
	}
	lo, hi = a.next, min(a.next+stealBlock, a.end)
	a.next = hi
	return lo, hi, true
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
	if !a.done && s.Keep >= 0 && s.Keep < 1 && a.next < a.end {
		keep := uint32(math.Ceil(float64(a.end-a.next) * s.Keep))
		// Giving away less than a block is not worth a round trip.
		if a.end-(a.next+keep) >= stealBlock {
			a.end = a.next + keep
		}
	}
	send(&pb.WorkerMessage{Msg: &pb.WorkerMessage_StealReply{StealReply: &pb.StealReply{
		JobId: s.JobId, ChunkId: s.ChunkId, Attempt: s.Attempt, NewEnd: a.end,
	}}})
}
