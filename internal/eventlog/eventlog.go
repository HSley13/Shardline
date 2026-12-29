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
	"sort"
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
	Mode         = "MODE"     // adaptive re-sharding switched on or off
	Reset        = "RESET"    // cluster restored to a clean state
	Scenario     = "SCENARIO" // a showcase scenario started, stepped or finished
	Start        = "START"    // a fresh run began (epoch 0)
	Standby      = "STANDBY"  // jobs paused until the next Start
	Control      = "CONTROL"  // a slow, fast, freeze, crash or heal command sent to a worker
	Steal        = "STEAL"    // an idle worker took over the tail of another's range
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

// Job summarizes one finished job for the dashboard's latency timeline.
type Job struct {
	UnixMs     int64   `json:"unixMs"`
	ID         uint64  `json:"id"`
	LatencyMs  float64 `json:"latencyMs"`
	Epoch      uint64  `json:"epoch"`
	Reassigned uint32  `json:"reassigned"`
	OK         bool    `json:"ok"`
	Accuracy   float64 `json:"accuracy"` // fraction of images classified correctly
}

// Sample is one second of history for the dashboard's charts.
type Sample struct {
	UnixMs    int64              `json:"unixMs"`
	ItemsPerS map[string]float64 `json:"itemsPerS"`           // ALIVE workers only
	LatencyMs float64            `json:"latencyMs,omitempty"` // median of jobs finished in this second
	Failed    int                `json:"failed,omitempty"`    // jobs that failed in this second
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
	queue chan func() // file writes, run in order by the writer goroutine
	done  chan struct{}

	// Owned by the writer goroutine (swapped by Restart through the queue).
	events, throughput *csv.Writer
	files              []*os.File

	mu      sync.Mutex
	start   time.Time // t_ms is measured from here
	recent  []Event
	jobs    []Job
	samples []Sample
	closed  bool
}

// New creates dir and the CSV files, and writes config.json from cfg.
func New(dir string, cfg any) (*Recorder, error) {
	r := &Recorder{start: time.Now(), queue: make(chan func(), 4096), done: make(chan struct{})}
	var err error
	if r.events, r.throughput, r.files, err = openFiles(dir, cfg); err != nil {
		return nil, err
	}
	go r.writer()
	return r, nil
}

// Restart begins a fresh recording in dir: new CSV files and config.json,
// t_ms counted from now, and the in-memory events, jobs and history cleared.
func (r *Recorder) Restart(dir string, cfg any) error {
	events, throughput, files, err := openFiles(dir, cfg)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.start = time.Now()
	r.recent, r.jobs, r.samples = nil, nil, nil
	r.mu.Unlock()
	// Swap on the writer goroutine, after every write queued before now.
	r.enqueue(func() {
		r.events.Flush()
		r.throughput.Flush()
		r.closeFiles()
		r.events, r.throughput, r.files = events, throughput, files
	})
	return nil
}

func openFiles(dir string, cfg any) (events, throughput *csv.Writer, files []*os.File, err error) {
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	if b, jerr := json.MarshalIndent(cfg, "", "  "); jerr == nil {
		if err = os.WriteFile(filepath.Join(dir, "config.json"), b, 0o644); err != nil {
			return
		}
	}
	create := func(name string, header ...string) *csv.Writer {
		if err != nil {
			return nil
		}
		var f *os.File
		if f, err = os.Create(filepath.Join(dir, name)); err != nil {
			return nil
		}
		files = append(files, f)
		w := csv.NewWriter(f)
		w.Write(header)
		w.Flush()
		err = w.Error()
		return w
	}
	events = create("events.csv", "t_ms", "unix_ms", "type", "worker", "epoch", "details")
	throughput = create("throughput.csv", "t_ms", "worker", "state", "window_items_per_s", "assigned_ratio", "actual_ratio", "drift")
	if err != nil {
		for _, f := range files {
			f.Close()
		}
	}
	return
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
	r.mu.Lock()
	e := Event{TMs: now.Sub(r.start).Milliseconds(), UnixMs: now.UnixMilli(), Type: typ, Worker: worker, Epoch: epoch, Details: details}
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
	r.mu.Lock()
	t := strconv.FormatInt(time.Since(r.start).Milliseconds(), 10)
	r.mu.Unlock()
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

// Job remembers a finished job (memory only; the client writes jobs.csv).
func (r *Recorder) Job(j Job) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = append(r.jobs, j)
	if len(r.jobs) > recentCap {
		r.jobs = r.jobs[len(r.jobs)-recentCap:]
	}
}

// Sample appends one second of history; the latency fields are filled from
// the jobs that finished since the previous sample.
func (r *Recorder) Sample(now time.Time, itemsPerS map[string]float64, keep int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := Sample{UnixMs: now.UnixMilli(), ItemsPerS: itemsPerS}
	since := now.Add(-time.Second).UnixMilli()
	if n := len(r.samples); n > 0 {
		since = r.samples[n-1].UnixMs
	}
	var lat []float64
	for i := len(r.jobs) - 1; i >= 0 && r.jobs[i].UnixMs > since; i-- {
		if r.jobs[i].OK {
			lat = append(lat, r.jobs[i].LatencyMs)
		} else {
			s.Failed++
		}
	}
	if len(lat) > 0 {
		sort.Float64s(lat)
		s.LatencyMs = lat[len(lat)/2]
	}
	r.samples = append(r.samples, s)
	if len(r.samples) > keep {
		r.samples = r.samples[len(r.samples)-keep:]
	}
}

// Samples returns the history, oldest first.
func (r *Recorder) Samples() []Sample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Sample(nil), r.samples...)
}

// RecentJobs returns up to n of the latest jobs, oldest first.
func (r *Recorder) RecentJobs(n int) []Job {
	r.mu.Lock()
	defer r.mu.Unlock()
	n = min(n, len(r.jobs))
	return append([]Job(nil), r.jobs[len(r.jobs)-n:]...)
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
