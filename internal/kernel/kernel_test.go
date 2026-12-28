package kernel

import (
	"math"
	"slices"
	"testing"
)

// Predictions for job seed 42, items 0–11, computed on darwin/arm64. The same
// test running on amd64 (CI, or Rosetta via GOARCH=amd64) proves predictions
// are bit-identical across architectures.
var golden = []float32{4, 6, 4, 4, 6, 5, 0, 7, 8, 1, 4, 3}

func TestGoldenPredictions(t *testing.T) {
	out := make([]float32, len(golden))
	NewProcessor(Default).Run(42, 0, uint32(len(golden)), 1, out)
	if !slices.Equal(out, golden) {
		t.Fatalf("predictions %v, want %v", out, golden)
	}
}

func TestModelAccuracyOnHeldOutImages(t *testing.T) {
	n := Digits.Len()
	preds := make([]float32, n)
	NewProcessor(Default).Run(0, 0, uint32(n), 1, preds)
	// tools/train_digits.py reports 0.9889 (445 of 450) for this model.
	if acc := Accuracy(0, preds); math.Abs(acc-445.0/450) > 1e-9 {
		t.Fatalf("accuracy %.4f, want %.4f", acc, 445.0/450)
	}
}

func TestEmulatedSpeedDoesNotChangeResults(t *testing.T) {
	base := make([]float32, 8)
	NewProcessor(Default).Run(7, 100, 108, 1, base)
	for _, factor := range []float64{1.67, 4, 10} {
		out := make([]float32, 8)
		NewProcessor(Default).Run(7, 100, 108, factor, out)
		if !slices.Equal(out, base) {
			t.Fatalf("factor %v changed the predictions: %v != %v", factor, out, base)
		}
	}
}

func TestSubrangesMatchWholeRange(t *testing.T) {
	whole := make([]float32, 10)
	NewProcessor(Default).Run(99, 0, 10, 1, whole)
	part := make([]float32, 4)
	NewProcessor(Default).Run(99, 3, 7, 1, part)
	if !slices.Equal(part, whole[3:7]) {
		t.Fatal("items differ when computed in a sub-range")
	}
}

func TestItemsWalkThroughTheImages(t *testing.T) {
	n := uint32(Digits.Len())
	a, b := make([]float32, Digits.Dim()), make([]float32, Digits.Dim())
	Input(5, 0, a)
	Input(5, n, b) // wraps around to the same image
	if !slices.Equal(a, b) || Label(5, 0) != Label(5, n) {
		t.Fatal("item n should wrap around to item 0's image")
	}
	Input(5, 1, b)
	if slices.Equal(a, b) {
		t.Fatal("consecutive items should be different images")
	}
	for _, v := range a {
		if v < 0 || v > 1 {
			t.Fatalf("pixel %v outside [0, 1]", v)
		}
	}
	for k := range n {
		if l := Label(0, k); l < 0 || l > 9 {
			t.Fatalf("label %d is not a digit", l)
		}
	}
}

func TestExtraWorkScalesWithFactor(t *testing.T) {
	// 3 items at factor 1.5 owe 1.5 extra predictions: one is made, 0.5 carried.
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

func TestClassifyMatchesRunAndScores(t *testing.T) {
	p := NewProcessor(Default)
	out := make([]float32, 40)
	p.Run(42, 0, 40, 1, out)
	for k := range uint32(40) {
		img := Pixels(42, k)
		if len(img) != 64 {
			t.Fatalf("image has %d pixels, want 64", len(img))
		}
		if got := p.Classify(img, 3); got != int(out[k]) {
			t.Fatalf("item %d: Classify = %d, Run = %v", k, got, out[k])
		}
		scores := p.Scores(img)
		best, sum := 0, 0.0
		for d, v := range scores {
			sum += v
			if v > scores[best] {
				best = d
			}
		}
		if best != int(out[k]) || math.Abs(sum-1) > 1e-9 {
			t.Fatalf("item %d: scores pick %d (sum %v), want %v", k, best, sum, out[k])
		}
	}
}
