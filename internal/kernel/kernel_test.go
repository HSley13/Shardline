package kernel

import (
	"math"
	"testing"
)

// Golden checksums for job seed 42, items 0–3, computed on darwin/arm64.
// The same test running on amd64 (CI, or Rosetta via GOARCH=amd64) proves the
// kernel is bit-identical across architectures.
var golden = []uint32{0xbf609384, 0xbf5f6ee3, 0xbf53d2b1, 0xbf5dc39d}

func TestGoldenChecksums(t *testing.T) {
	out := make([]float32, len(golden))
	NewProcessor(Default).Run(42, 0, uint32(len(golden)), 1, out)
	for i, want := range golden {
		if got := math.Float32bits(out[i]); got != want {
			t.Errorf("item %d: checksum bits %#08x, want %#08x", i, got, want)
		}
	}
}

func TestEmulatedSpeedDoesNotChangeResults(t *testing.T) {
	base := make([]float32, 8)
	NewProcessor(Default).Run(7, 100, 108, 1, base)
	for _, factor := range []float64{1.67, 4, 10} {
		out := make([]float32, 8)
		NewProcessor(Default).Run(7, 100, 108, factor, out)
		for i := range out {
			if out[i] != base[i] {
				t.Fatalf("factor %v changed item %d: %v != %v", factor, 100+i, out[i], base[i])
			}
		}
	}
}

func TestSubrangesMatchWholeRange(t *testing.T) {
	whole := make([]float32, 10)
	NewProcessor(Default).Run(99, 0, 10, 1, whole)
	part := make([]float32, 4)
	NewProcessor(Default).Run(99, 3, 7, 1, part)
	for i, v := range part {
		if v != whole[3+i] {
			t.Fatalf("item %d differs when computed in a sub-range", 3+i)
		}
	}
}

func TestInputsDifferAcrossItemsAndJobs(t *testing.T) {
	a, b, c := make([]float32, Dim), make([]float32, Dim), make([]float32, Dim)
	Input(1, 0, a)
	Input(1, 1, b)
	Input(2, 0, c)
	if a[0] == b[0] && a[1] == b[1] || a[0] == c[0] && a[1] == c[1] {
		t.Fatal("inputs should differ across items and job seeds")
	}
	for _, v := range a {
		if v < -1 || v >= 1 {
			t.Fatalf("input %v outside [-1, 1)", v)
		}
	}
}

func TestExtraWorkScalesWithFactor(t *testing.T) {
	// Count Infer calls indirectly through the carried debt: 3 items at factor
	// 1.5 owe 1.5 extra items, so one extra is done and 0.5 is carried.
	p := NewProcessor(Default)
	p.Run(1, 0, 3, 1.5, make([]float32, 3))
	if p.debt != 0.5 {
		t.Fatalf("carried debt = %v, want 0.5", p.debt)
	}
}

func BenchmarkInfer(b *testing.B) {
	p := NewProcessor(Default)
	out := make([]float32, 1)
	for i := 0; b.Loop(); i++ {
		p.Run(uint64(i), 0, 1, 1, out)
	}
}
