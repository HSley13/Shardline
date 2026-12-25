// Package eventlog records what the coordinator does: events.csv (membership,
// re-shards, reassignments), throughput.csv (one row per worker per drift
// check) and config.json. Writes happen on a background goroutine, so callers
// can record while holding their own locks without doing file I/O. The most
// recent events are also kept in memory for the dashboard.
package eventlog

import (
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

// Event types.
const (
	WorkerJoined = "WORKER_JOINED"
	WorkerLeft   = "WORKER_LEFT"
	Suspected    = "SUSPECTED"
	Recovered    = "RECOVERED"
	Dead         = "DEAD"
	Reshard      = "RESHARD"
	Reassign     = "REASSIGN"
	JobFailed    = "JOB_FAILED"
)

const recentCap = 200

type Event struct {
	TMs     int64  `json:"tMs"`    // milliseconds since the coordinator started
	UnixMs  int64  `json:"unixMs"` // wall-clock time
	Type    string `json:"type"`
	Worker  string `json:"worker,omitempty"`
	Epoch   uint64 `json:"epoch"`
	Details string `json:"details,omitempty"`
}

type ThroughputRow struct {
	Worker    string
	State     string
	ItemsPerS float64
	Assigned  float64
	Actual    float64
	Drift     float64
}

type Recorder struct {
	start time.Time
	queue chan func() // file writes, run in order by the writer goroutine
	done  chan struct{}

	events, throughput *csv.Writer
	files              []*os.File

	mu     sync.Mutex
	recent []Event
	closed bool
}

// New creates dir and the CSV files, and writes config.json from cfg.
func New(dir string, cfg any) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if b, err := json.MarshalIndent(cfg, "", "  "); err == nil {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644); err != nil {
			return nil, err
		}
	}
	r := &Recorder{start: time.Now(), queue: make(chan func(), 4096), done: make(chan struct{})}
	var err error
	if r.events, err = r.create(dir, "events.csv", "t_ms", "unix_ms", "type", "worker", "epoch", "details"); err != nil {
		r.closeFiles()
		return nil, err
	}
	if r.throughput, err = r.create(dir, "throughput.csv", "t_ms", "worker", "state", "window_items_per_s", "assigned_ratio", "actual_ratio", "drift"); err != nil {
		r.closeFiles()
		return nil, err
	}
	go r.writer()
	return r, nil
}

func (r *Recorder) create(dir, name string, header ...string) (*csv.Writer, error) {
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	r.files = append(r.files, f)
	w := csv.NewWriter(f)
	w.Write(header)
	w.Flush()
	return w, w.Error()
}

func (r *Recorder) writer() {
	defer close(r.done)
	for f := range r.queue {
		f()
	}
}

// enqueue schedules a write. If the writer has fallen far behind, or the
// recorder is closed, the write is dropped rather than blocking or panicking.
func (r *Recorder) enqueue(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	select {
	case r.queue <- f:
	default:
	}
}

func (r *Recorder) Event(typ, worker string, epoch uint64, details string) {
	now := time.Now()
	e := Event{TMs: now.Sub(r.start).Milliseconds(), UnixMs: now.UnixMilli(), Type: typ, Worker: worker, Epoch: epoch, Details: details}
	r.mu.Lock()
	r.recent = append(r.recent, e)
	if len(r.recent) > recentCap {
		r.recent = r.recent[len(r.recent)-recentCap:]
	}
	r.mu.Unlock()
	r.enqueue(func() {
		r.events.Write([]string{
			strconv.FormatInt(e.TMs, 10), strconv.FormatInt(e.UnixMs, 10),
			e.Type, e.Worker, strconv.FormatUint(e.Epoch, 10), e.Details,
		})
		r.events.Flush()
	})
}

func (r *Recorder) Throughput(rows []ThroughputRow) {
	t := strconv.FormatInt(time.Since(r.start).Milliseconds(), 10)
	r.enqueue(func() {
		for _, row := range rows {
			r.throughput.Write([]string{
				t, row.Worker, row.State,
				fmtF(row.ItemsPerS, 2), fmtF(row.Assigned, 5), fmtF(row.Actual, 5), fmtF(row.Drift, 5),
			})
		}
		r.throughput.Flush()
	})
}

// Recent returns up to n of the latest events, oldest first.
func (r *Recorder) Recent(n int) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n > len(r.recent) {
		n = len(r.recent)
	}
	return append([]Event(nil), r.recent[len(r.recent)-n:]...)
}

// Close flushes pending writes and closes the files.
func (r *Recorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	close(r.queue)
	r.mu.Unlock()
	<-r.done
	r.closeFiles()
}

func (r *Recorder) closeFiles() {
	for _, f := range r.files {
		f.Close()
	}
}

func fmtF(x float64, prec int) string { return strconv.FormatFloat(x, 'f', prec, 64) }
