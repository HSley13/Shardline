package metrics

import (
	"math"
	"testing"
)

func TestWindowMeanAndEviction(t *testing.T) {
	w := NewWindow(3)
	if w.Mean() != 0 || w.Len() != 0 {
		t.Fatal("empty window should have mean 0 and length 0")
	}
	w.Add(3)
	w.Add(6)
	if w.Mean() != 4.5 || w.Len() != 2 {
		t.Fatalf("mean %v len %d, want 4.5 2", w.Mean(), w.Len())
	}
	w.Add(9)
	w.Add(12) // evicts 3
	if w.Mean() != 9 || w.Len() != 3 {
		t.Fatalf("mean %v len %d, want 9 3", w.Mean(), w.Len())
	}
}

func TestWindowRunningSumStaysAccurate(t *testing.T) {
	w := NewWindow(10)
	for i := range 100_000 {
		w.Add(float64(i % 7))
	}
	// The last 10 values of i%7 for i = 99990..99999.
	var want float64
	for i := 99_990; i < 100_000; i++ {
		want += float64(i % 7)
	}
	if math.Abs(w.Mean()-want/10) > 1e-9 {
		t.Fatalf("mean %v, want %v", w.Mean(), want/10)
	}
}
