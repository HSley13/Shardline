package coordinator

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

// stealTimeout clears a request whose victim never answered (e.g. frozen).
const stealTimeout = time.Second

// stealForLocked runs when thief has just delivered a result of j. If it has
// no other range of j left, it asks the worker whose range is expected to
// finish last to give up the tail of it. The split keeps the victim a share
// of what is left in proportion to the two workers' rates, so both finish
// together.
//
// The coordinator does not know how far the victim has got, and estimating
// it from the victim's measured rate fails exactly when stealing matters: a
// worker that has just slowed down still has its old, fast rate. So it only
// picks the victim and sends the thief's rate; the victim knows its position
// and its live pace, makes the cut itself, and refuses if too little is left
// (see the worker). keep, from measured rates, is only its fallback.
func (c *Coordinator) stealForLocked(j *job, thief *worker) {
	if !c.stealing || j.finished || thief.state != pb.WorkerState_ALIVE {
		return
	}
	for _, p := range j.pending {
		if p.w == thief {
			return // still busy with this job
		}
	}
	thiefRate, _ := c.throughputLocked(thief)
	if thiefRate <= 0 {
		return
	}
	now := time.Now()
	busy := false // a candidate exists, but a request is already in flight for it
	var victim *pendingChunk
	var victimKey chunkKey
	var victimRate float64
	var latest time.Time
	for key, p := range j.pending {
		if p.w.state != pb.WorkerState_ALIVE {
			continue
		}
		if p.stealTo != nil {
			busy = true
			continue
		}
		rate, _ := c.throughputLocked(p.w)
		if rate <= 0 {
			continue
		}
		finish := p.sent.Add(time.Duration(float64(p.end-p.begin) / rate * float64(time.Second)))
		if victim == nil || finish.After(latest) {
			victim, victimKey, victimRate, latest = p, key, rate, finish
		}
	}
	if victim == nil {
		if busy {
			// Try again when that request is answered (see retryWaitingLocked).
			if j.waiting == nil {
				j.waiting = map[*worker]bool{}
			}
			j.waiting[thief] = true
		}
		return
	}
	keep := victimRate / (victimRate + thiefRate)
	if victim.w.enqueue(&pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Steal{Steal: &pb.Steal{
		JobId: j.id, ChunkId: victimKey.chunk, Attempt: victimKey.attempt, Keep: keep, ThiefRate: thiefRate,
	}}}) {
		victim.stealTo, victim.stealAt = thief, now
	}
}

// stealReply shortens the victim's range to the end it reports and sends the
// tail to the thief as a new range.
func (c *Coordinator) stealReply(w *worker, r *pb.StealReply) {
	c.mu.Lock()
	var sends []outgoing
	defer func() {
		c.mu.Unlock()
		c.dispatch(sends)
	}()
	j := c.jobs[r.JobId]
	if j == nil || j.finished {
		return
	}
	p := j.pending[chunkKey{r.ChunkId, r.Attempt}]
	if p == nil || p.w != w || p.stealTo == nil {
		return
	}
	thief := p.stealTo
	p.stealTo = nil
	defer c.retryWaitingLocked(j)
	if r.NewEnd >= p.end || r.NewEnd <= p.begin {
		return // nothing given
	}
	begin, end := r.NewEnd, p.end
	p.end = r.NewEnd
	// If the thief has gone meanwhile, sending fails and the deadline check
	// hands the tail to the live workers, like any lost range.
	sends = append(sends, c.addChunkLocked(j, thief, begin, end, 0))
	j.stolen++
	if j.stolenFrom == nil {
		j.stolenFrom = map[string]uint32{}
	}
	j.stolenFrom[w.name] += end - begin
}

// stealLogEvery bounds how often steals are written to the event log. Idle
// workers take a few leftover images in almost every job, so one event per
// job would drown the events that matter (slowdowns, re-balances, failures).
const stealLogEvery = 5 * time.Second

// stealTally accumulates steals until they are logged.
type stealTally struct {
	jobs, ranges int
	from         map[string]uint32 // images taken over, by victim
}

// tallyStealsLocked adds a finished job's steals, and logs the tally at once
// if nothing was logged recently: the first steals after a slowdown show up
// immediately, and later ones at most every stealLogEvery.
func (c *Coordinator) tallyStealsLocked(j *job, now time.Time) {
	if j.stolen == 0 {
		return
	}
	if c.steals.from == nil {
		c.steals.from = map[string]uint32{}
	}
	c.steals.jobs++
	c.steals.ranges += int(j.stolen)
	for name, n := range j.stolenFrom {
		c.steals.from[name] += n
	}
	c.flushStealsLocked(now)
}

// flushStealsLocked writes the tally as one event, unless one was written less
// than stealLogEvery ago: "jobs=12 ranges=14 items=230 from=medium:200,tiny:30".
func (c *Coordinator) flushStealsLocked(now time.Time) {
	if c.steals.jobs == 0 || now.Sub(c.stealLogged) < stealLogEvery {
		return
	}
	names := make([]string, 0, len(c.steals.from))
	var items uint32
	for name, n := range c.steals.from {
		names = append(names, name)
		items += n
	}
	// Largest first, so the slowed worker leads the list.
	sort.Slice(names, func(a, b int) bool {
		if c.steals.from[names[a]] != c.steals.from[names[b]] {
			return c.steals.from[names[a]] > c.steals.from[names[b]]
		}
		return names[a] < names[b]
	})
	from := make([]string, len(names))
	for i, name := range names {
		from[i] = fmt.Sprintf("%s:%d", name, c.steals.from[name])
	}
	c.rec.Event(eventlog.Steal, "", c.epoch, fmt.Sprintf("jobs=%d ranges=%d items=%d from=%s",
		c.steals.jobs, c.steals.ranges, items, strings.Join(from, ",")))
	c.steals, c.stealLogged = stealTally{}, now
}

// retryWaitingLocked gives the workers that were waiting for a request in
// flight their turn, now that it is resolved.
func (c *Coordinator) retryWaitingLocked(j *job) {
	waiting := j.waiting
	j.waiting = nil
	for w := range waiting {
		c.stealForLocked(j, w)
	}
}

// expireStealsLocked forgets requests that were never answered.
func (c *Coordinator) expireStealsLocked(now time.Time) {
	for _, j := range c.jobs {
		expired := false
		for _, p := range j.pending {
			if p.stealTo != nil && now.Sub(p.stealAt) > stealTimeout {
				p.stealTo, expired = nil, true
			}
		}
		if expired {
			c.retryWaitingLocked(j)
		}
	}
}

// SetStealing turns work stealing on or off.
func (c *Coordinator) SetStealing(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stealing == on {
		return
	}
	c.stealing = on
	c.rec.Event(eventlog.Mode, "", c.epoch, fmt.Sprintf("work_stealing=%v", on))
	c.log.Info("work stealing changed", "on", on)
}
