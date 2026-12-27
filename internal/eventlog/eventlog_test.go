package eventlog

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func readCSV(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestRecorderWritesFiles(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir, map[string]any{"adaptive": true})
	if err != nil {
		t.Fatal(err)
	}
	r.Event(WorkerJoined, "fast", 1, "speed=100")
	r.Event(Reshard, "", 2, "reason=DRIFT")
	r.Throughput([]ThroughputRow{{Worker: "fast", State: "ALIVE", ItemsPerS: 2000, Assigned: 0.5, Actual: 0.6, Drift: 0.2}})
	r.Close()

	ev := readCSV(t, filepath.Join(dir, "events.csv"))
	if len(ev) != 3 || ev[1][2] != WorkerJoined || ev[2][4] != "2" {
		t.Fatalf("events.csv = %v", ev)
	}
	tp := readCSV(t, filepath.Join(dir, "throughput.csv"))
	if len(tp) != 2 || tp[1][1] != "fast" || tp[1][6] != "0.20000" {
		t.Fatalf("throughput.csv = %v", tp)
	}
	if _, err := os.Stat(filepath.Join(dir, "config.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRecentKeepsLatest(t *testing.T) {
	r, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for i := range recentCap + 10 {
		r.Event(Reassign, "", uint64(i), "")
	}
	got := r.Recent(3)
	if len(got) != 3 || got[2].Epoch != recentCap+9 || got[0].Epoch != recentCap+7 {
		t.Fatalf("Recent(3) = %+v", got)
	}
	if len(r.Recent(1000)) != recentCap {
		t.Fatalf("recent buffer should be capped at %d", recentCap)
	}
}

func TestWritesAfterCloseAreIgnored(t *testing.T) {
	r, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	r.Event(Dead, "w", 1, "") // must not panic
	r.Throughput(nil)
	r.Close() // idempotent
}

func TestSampleTakesMedianLatencyOfJobsSinceLastSample(t *testing.T) {
	r, err := New(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	base := time.UnixMilli(10_000)
	r.Sample(base, map[string]float64{"a": 1}, 3)
	for i, lat := range []float64{300, 100, 200} {
		r.Job(Job{UnixMs: base.UnixMilli() + int64(100*(i+1)), LatencyMs: lat, OK: true})
	}
	r.Job(Job{UnixMs: base.UnixMilli() + 500, OK: false})
	r.Sample(base.Add(time.Second), nil, 3)
	got := r.Samples()
	if len(got) != 2 || got[1].LatencyMs != 200 || got[1].Failed != 1 {
		t.Fatalf("samples = %+v", got)
	}
	for i := range 5 {
		r.Sample(base.Add(time.Duration(2+i)*time.Second), nil, 3)
	}
	if len(r.Samples()) != 3 {
		t.Fatalf("history should keep the last 3 samples, got %d", len(r.Samples()))
	}
}

func TestRestartBeginsAFreshRecording(t *testing.T) {
	base := t.TempDir()
	r, err := New(filepath.Join(base, "run1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Event(WorkerJoined, "a", 1, "")
	r.Job(Job{UnixMs: 1, OK: true})
	r.Sample(time.Now(), nil, 10)
	if err := r.Restart(filepath.Join(base, "run2"), map[string]int{"x": 1}); err != nil {
		t.Fatal(err)
	}
	if len(r.Recent(10)) != 0 || len(r.RecentJobs(10)) != 0 || len(r.Samples()) != 0 {
		t.Fatal("Restart should clear events, jobs and history")
	}
	r.Event(Start, "", 0, "")
	r.Close()
	old := readCSV(t, filepath.Join(base, "run1", "events.csv"))
	fresh := readCSV(t, filepath.Join(base, "run2", "events.csv"))
	if len(old) != 2 || old[1][2] != WorkerJoined {
		t.Fatalf("run1 events = %v", old)
	}
	if len(fresh) != 2 || fresh[1][2] != Start || fresh[1][4] != "0" {
		t.Fatalf("run2 events = %v", fresh)
	}
}
