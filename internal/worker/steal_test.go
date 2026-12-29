package worker

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
)

// collector records what a worker sends, in order.
type collector chan *pb.WorkerMessage

func (c collector) send(m *pb.WorkerMessage) { c <- m }

func (c collector) next(t *testing.T) *pb.WorkerMessage {
	t.Helper()
	select {
	case m := <-c:
		return m
	case <-time.After(5 * time.Second):
		t.Fatal("nothing sent")
		return nil
	}
}

func (c collector) none(t *testing.T) {
	t.Helper()
	select {
	case m := <-c:
		t.Fatalf("unexpected message %v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func checkResult(t *testing.T, r *pb.ChunkResult, seed uint64, begin, end uint32) {
	t.Helper()
	if r.Begin != begin || r.End != end || len(r.Checksums) != int(end-begin) {
		t.Fatalf("result [%d,%d) with %d values, want [%d,%d)", r.Begin, r.End, len(r.Checksums), begin, end)
	}
	want := make([]float32, end-begin)
	kernel.NewProcessor(kernel.Default).Run(seed, begin, end, 1, want)
	for i := range want {
		if r.Checksums[i] != want[i] {
			t.Fatalf("item %d: %v, want %v", begin+uint32(i), r.Checksums[i], want[i])
		}
	}
}

func TestStealBeforeTheRangeStarts(t *testing.T) {
	w := New(config.Worker{Name: "w", Speed: 100, Threads: 1}, quiet)
	out := make(collector, 8)
	ch := &pb.Chunk{JobId: 1, ChunkId: 2, JobSeed: 5, Begin: 100, End: 200}
	w.ranges.add(ch)
	w.steal(&pb.Steal{JobId: 1, ChunkId: 2, Keep: 0.25}, out.send)
	reply := out.next(t).GetStealReply()
	if reply == nil || reply.NewEnd != 125 {
		t.Fatalf("reply %v, want new end 125", reply)
	}
	w.process(context.Background(), kernel.NewProcessor(kernel.Default), ch, out.send)
	checkResult(t, out.next(t).GetResult(), 5, 100, 125)
}

func TestStealWhileRunningRepliesBeforeTheResult(t *testing.T) {
	w := New(config.Worker{Name: "w", Speed: 100, Threads: 1}, quiet)
	w.control(&pb.WorkerControl{Action: pb.WorkerControl_SLOW, Factor: 20}) // slow enough to cut mid-range
	out := make(collector, 8)
	ch := &pb.Chunk{JobId: 3, ChunkId: 0, JobSeed: 9, Begin: 0, End: 64}
	w.ranges.add(ch)
	done := make(chan struct{})
	go func() {
		w.process(context.Background(), kernel.NewProcessor(kernel.Default), ch, out.send)
		close(done)
	}()

	a := w.ranges.get(rangeKey{3, 0, 0})
	for {
		a.mu.Lock()
		started := a.next > 0
		a.mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	w.steal(&pb.Steal{JobId: 3, ChunkId: 0, Keep: 0.5}, out.send)
	first := out.next(t)
	reply := first.GetStealReply()
	if reply == nil {
		t.Fatalf("first message %v, want the steal reply before the result", first)
	}
	if reply.NewEnd <= stealBlock || reply.NewEnd >= 64 {
		t.Fatalf("new end %d: the cut should fall inside the range, after the first block", reply.NewEnd)
	}
	<-done
	checkResult(t, out.next(t).GetResult(), 9, 0, reply.NewEnd)
}

func TestNoStealAfterTheRangeOrWhileFrozen(t *testing.T) {
	w := New(config.Worker{Name: "w", Speed: 100, Threads: 1}, quiet)
	out := make(collector, 8)
	ch := &pb.Chunk{JobId: 4, ChunkId: 1, JobSeed: 2, Begin: 0, End: 40}
	w.ranges.add(ch)
	w.process(context.Background(), kernel.NewProcessor(kernel.Default), ch, out.send)
	checkResult(t, out.next(t).GetResult(), 2, 0, 40)
	w.steal(&pb.Steal{JobId: 4, ChunkId: 1, Keep: 0.5}, out.send)
	out.none(t) // finished: the result already went out

	ch = &pb.Chunk{JobId: 5, ChunkId: 1, JobSeed: 2, Begin: 0, End: 40}
	w.ranges.add(ch)
	w.control(&pb.WorkerControl{Action: pb.WorkerControl_FREEZE})
	w.steal(&pb.Steal{JobId: 5, ChunkId: 1, Keep: 0.5}, out.send)
	out.none(t) // a hung worker answers nothing
	w.control(&pb.WorkerControl{Action: pb.WorkerControl_HEAL})

	// Too little left to give: the reply keeps the old end.
	ch = &pb.Chunk{JobId: 6, ChunkId: 1, JobSeed: 2, Begin: 0, End: 12}
	w.ranges.add(ch)
	w.steal(&pb.Steal{JobId: 6, ChunkId: 1, Keep: 0.5}, out.send)
	if r := out.next(t).GetStealReply(); r == nil || r.NewEnd != 12 {
		t.Fatalf("reply %v, want new end 12 (nothing given)", r)
	}
	if a := w.ranges.get(rangeKey{5, 1, 0}); a.end != 40 {
		t.Fatalf("a frozen worker's range was cut to %d", a.end)
	}
}

func TestStealSplitsByLivePace(t *testing.T) {
	a := &activeRange{next: 40, end: 140, started: time.Now().Add(-time.Second), computed: 40} // 40 images/s
	if f := a.keepFor(&pb.Steal{Keep: 0.5, ThiefRate: 360}); math.Abs(f-0.1) > 0.01 {
		t.Fatalf("keep %.3f, want about 0.1 (40 / (40 + 360))", f)
	}
	a.computed = 0 // nothing done yet: no pace, so the coordinator's keep
	if f := a.keepFor(&pb.Steal{Keep: 0.5, ThiefRate: 360}); f != 0.5 {
		t.Fatalf("keep %.3f, want 0.5", f)
	}
}
