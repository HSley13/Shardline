package scheduler

import (
	"math/rand/v2"
	"slices"
	"testing"
)

func sum(xs []int) int {
	t := 0
	for _, x := range xs {
		t += x
	}
	return t
}

func TestSplitProportional(t *testing.T) {
	// Speeds 100, 60, 15 → 57 %, 34 %, 9 % (README §4.1), no floor.
	got := Split(1000, []float64{100, 60, 15}, 0)
	want := []int{571, 343, 86}
	if !slices.Equal(got, want) {
		t.Fatalf("Split = %v, want %v", got, want)
	}
}

func TestSplitLargestRemainder(t *testing.T) {
	// Three equal shares of 10: quotas 3.33 each, the leftover item goes to index 0.
	got := Split(10, []float64{1, 1, 1}, 0)
	if !slices.Equal(got, []int{4, 3, 3}) {
		t.Fatalf("Split = %v, want [4 3 3]", got)
	}
}

func TestSplitFloor(t *testing.T) {
	// A worker with a negligible ratio still gets ⌈1 % of 1000⌉ = 10 items.
	got := Split(1000, []float64{0.999, 0.001}, 0.01)
	if got[1] < 10 || sum(got) != 1000 {
		t.Fatalf("Split = %v, want second ≥ 10 and total 1000", got)
	}
	// Zero ratio still gets the minimum of one item.
	got = Split(50, []float64{1, 0}, 0.001)
	if got[1] != 1 || sum(got) != 50 {
		t.Fatalf("Split = %v, want [49 1]", got)
	}
}

func TestSplitFewerItemsThanWorkers(t *testing.T) {
	got := Split(2, []float64{1, 5, 3}, 0.01)
	if sum(got) != 2 || got[1] != 1 || got[2] != 1 {
		t.Fatalf("Split = %v, want the two largest ratios to get one item each", got)
	}
}

func TestSplitEdgeCases(t *testing.T) {
	if got := Split(7, []float64{3}, 0.01); !slices.Equal(got, []int{7}) {
		t.Errorf("single worker: %v", got)
	}
	if got := Split(0, []float64{1, 2}, 0.01); sum(got) != 0 {
		t.Errorf("zero items: %v", got)
	}
	if got := Split(5, nil, 0.01); len(got) != 0 {
		t.Errorf("no workers: %v", got)
	}
	if got := Split(9, []float64{0, 0, 0}, 0); !slices.Equal(got, []int{3, 3, 3}) {
		t.Errorf("all-zero ratios should split equally: %v", got)
	}
}

func TestSplitAlwaysSumsToN(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		k := 1 + r.IntN(8)
		ratios := make([]float64, k)
		for i := range ratios {
			ratios[i] = r.Float64()
		}
		n := r.IntN(5000)
		minShare := r.Float64() * 0.05
		got := Split(n, ratios, minShare)
		if sum(got) != n {
			t.Fatalf("Split(%d, %v, %v) = %v sums to %d", n, ratios, minShare, got, sum(got))
		}
		for _, c := range got {
			if c < 0 {
				t.Fatalf("negative count in %v", got)
			}
		}
	}
}

func TestRanges(t *testing.T) {
	got := Ranges([]int{3, 0, 2})
	want := []Range{{0, 3}, {3, 3}, {3, 5}}
	if !slices.Equal(got, want) {
		t.Fatalf("Ranges = %v, want %v", got, want)
	}
}
