// Package scheduler turns shard ratios into item counts and contiguous ranges.
package scheduler

import (
	"math"
	"sort"
)

// Range is a half-open range of item indices [Begin, End).
type Range struct{ Begin, End uint32 }

func (r Range) Len() int { return int(r.End - r.Begin) }

// Normalize scales weights to sum to 1. Non-positive totals give equal shares.
func Normalize(weights []float64) []float64 {
	out := make([]float64, len(weights))
	var sum float64
	for _, w := range weights {
		sum += max(w, 0)
	}
	for i, w := range weights {
		if sum > 0 {
			out[i] = max(w, 0) / sum
		} else {
			out[i] = 1 / float64(len(weights))
		}
	}
	return out
}

// Split divides n items among workers in proportion to ratios.
//
// Every worker first receives a floor of max(1, ⌈minShare·n⌉) items, so its
// throughput keeps being measured even when its ratio is tiny; when n is too
// small for that, there is no floor. The remaining items are shared out in
// proportion to ratios by the largest-remainder method, so the counts always
// sum to exactly n. Ties go to the lower index, keeping Split deterministic.
func Split(n int, ratios []float64, minShare float64) []int {
	k := len(ratios)
	counts := make([]int, k)
	if k == 0 || n <= 0 {
		return counts
	}
	floor := max(1, int(math.Ceil(minShare*float64(n))))
	if floor*k > n {
		floor = 0
	}
	for i := range counts {
		counts[i] = floor
	}

	rest := n - floor*k
	shares := Normalize(ratios)
	type rem struct {
		i    int
		frac float64
	}
	rems := make([]rem, k)
	given := 0
	for i, s := range shares {
		q := s * float64(rest)
		whole := int(q)
		counts[i] += whole
		given += whole
		rems[i] = rem{i, q - float64(whole)}
	}
	sort.SliceStable(rems, func(a, b int) bool { return rems[a].frac > rems[b].frac })
	for j := 0; given < rest; j++ {
		counts[rems[j%k].i]++
		given++
	}
	return counts
}

// Ranges lays counts out as consecutive ranges starting at item 0.
func Ranges(counts []int) []Range {
	out := make([]Range, len(counts))
	var next uint32
	for i, c := range counts {
		out[i] = Range{next, next + uint32(c)}
		next += uint32(c)
	}
	return out
}
