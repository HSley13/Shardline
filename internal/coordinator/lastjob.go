package coordinator

import (
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
)

// finishedJob is what LastJob needs from a completed job.
type finishedJob struct {
	id      uint64
	seed    uint64
	preds   []float32
	timings []*pb.ChunkTiming
}

// Digit is one classified image of a job, for the dashboard.
type Digit struct {
	Item   uint32 `json:"item"`
	Pixels []int  `json:"pixels"` // 64 values, 0–16
	Label  int    `json:"label"`
	Digit  int    `json:"digit"`
	Worker string `json:"worker"`
}

// JobDigits summarizes the latest completed job: how many images each worker
// classified, how many were right, and a sample of the images themselves.
type JobDigits struct {
	JobID    uint64         `json:"jobId"`
	Items    int            `json:"items"`
	Correct  int            `json:"correct"`
	ByWorker map[string]int `json:"byWorker"`
	Sample   []Digit        `json:"sample"`
}

// LastJob returns the latest completed job with about perWorker sample images
// from each worker's ranges, plus every misclassified image (up to maxWrong).
// It is nil before the first job of a run.
func (c *Coordinator) LastJob(perWorker, maxWrong int) *JobDigits {
	c.mu.Lock()
	lj := c.lastJob
	c.mu.Unlock()
	if lj == nil {
		return nil
	}
	owner := make([]string, len(lj.preds))
	out := &JobDigits{JobID: lj.id, Items: len(lj.preds), ByWorker: map[string]int{}}
	for _, t := range lj.timings {
		for k := t.Begin; k < t.End && int(k) < len(owner); k++ {
			owner[k] = t.WorkerName
		}
		out.ByWorker[t.WorkerName] += int(t.End - t.Begin)
	}
	digit := func(k uint32) Digit {
		px := kernel.Pixels(lj.seed, k)
		ints := make([]int, len(px))
		for i, v := range px {
			ints[i] = int(v)
		}
		return Digit{Item: k, Pixels: ints, Label: kernel.Label(lj.seed, k), Digit: int(lj.preds[k]), Worker: owner[k]}
	}
	picked := map[uint32]bool{}
	for _, t := range lj.timings {
		n := t.End - t.Begin
		take := min(uint32(perWorker), n)
		for i := range take {
			k := t.Begin + i*n/take // spread over the range
			if !picked[k] {
				picked[k] = true
				out.Sample = append(out.Sample, digit(k))
			}
		}
	}
	wrong := 0
	for k, p := range lj.preds {
		ok := int(p) == kernel.Label(lj.seed, uint32(k))
		if ok {
			out.Correct++
		} else if wrong < maxWrong && !picked[uint32(k)] {
			wrong++
			picked[uint32(k)] = true
			out.Sample = append(out.Sample, digit(uint32(k)))
		}
	}
	return out
}

// Digits is LastJob with the dashboard's sample sizes; nil before the first job.
func (c *Coordinator) Digits() any {
	if d := c.LastJob(4, 8); d != nil {
		return d
	}
	return nil
}
