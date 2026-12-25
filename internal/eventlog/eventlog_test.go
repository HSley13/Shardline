package eventlog

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"testing"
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
