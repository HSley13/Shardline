package assembler

import (
	"slices"
	"testing"
)

func TestAssembleInAnyOrder(t *testing.T) {
	a := New(5)
	if _, err := a.Add(3, []float32{3, 4}); err != nil {
		t.Fatal(err)
	}
	if a.Done() || a.Remaining() != 3 {
		t.Fatalf("remaining = %d, want 3", a.Remaining())
	}
	if _, err := a.Add(0, []float32{0, 1, 2}); err != nil {
		t.Fatal(err)
	}
	if !a.Done() || !slices.Equal(a.Result(), []float32{0, 1, 2, 3, 4}) {
		t.Fatalf("result = %v", a.Result())
	}
}

func TestFirstResultWins(t *testing.T) {
	a := New(4)
	a.Add(0, []float32{1, 1, 1, 1})
	// A late duplicate (e.g. from a falsely suspected worker) changes nothing.
	added, err := a.Add(1, []float32{9, 9})
	if err != nil || added != 0 {
		t.Fatalf("added = %d, err = %v; want 0, nil", added, err)
	}
	if !slices.Equal(a.Result(), []float32{1, 1, 1, 1}) {
		t.Fatalf("result = %v", a.Result())
	}
}

func TestOverlappingReassignment(t *testing.T) {
	// Original chunk [0, 6) is reassigned as [0, 3) and [3, 6); the original
	// worker then returns part of its range late.
	a := New(6)
	a.Add(0, []float32{1, 2, 3})
	added, _ := a.Add(2, []float32{3, 4, 5, 6})
	if added != 3 || !a.Done() {
		t.Fatalf("added = %d, done = %v; want 3, true", added, a.Done())
	}
}

func TestOutOfRangeRejected(t *testing.T) {
	a := New(3)
	if _, err := a.Add(2, []float32{1, 2}); err == nil {
		t.Fatal("expected an error for a range past the end")
	}
	if a.Remaining() != 3 {
		t.Fatal("a rejected range must not fill anything")
	}
}
