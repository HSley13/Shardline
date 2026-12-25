// Package kernel is the stand-in for model inference: a stack of dense layers
// applied to deterministic input vectors. It does real floating-point work,
// so CPU contention genuinely slows it down, and its results are bit-identical
// on every architecture, so any node's output can be verified by any other.
//
// Cross-architecture determinism needs two precautions:
//   - every product is rounded with an explicit float32 conversion, which the
//     Go spec guarantees prevents fusing a*b+c into one FMA instruction (arm64
//     would otherwise fuse and amd64 would not);
//   - the activation is softsign, x/(1+|x|), built only from exactly-rounded
//     IEEE operations, instead of math.Tanh, whose result can differ by an ulp
//     between architectures.
package kernel

import (
	"math"
	"time"
)

const (
	Dim    = 256
	Layers = 8

	modelSeed = 0x5348415244 // "SHARD"
	// weightScale keeps pre-activations small; a power of two, so scaling is exact.
	weightScale = 1.0 / 16
)

// RefItemsPerSecond is the single-thread throughput that maps to speed_score 100
// when a worker measures itself with --speed auto (about an Apple M-series core).
const RefItemsPerSecond = 2000

// Model holds the fixed weights shared by every node.
type Model struct {
	w [Layers][]float32 // Dim×Dim, row-major
	b [Layers][]float32 // Dim
}

// Default is the model every node uses. It is generated from a fixed seed, so
// no weights need to be shipped.
var Default = NewModel()

func NewModel() *Model {
	m := &Model{}
	s := uint64(modelSeed)
	for l := range Layers {
		m.w[l] = make([]float32, Dim*Dim)
		for i := range m.w[l] {
			m.w[l][i] = unitFloat(&s) * weightScale
		}
		m.b[l] = make([]float32, Dim)
		for i := range m.b[l] {
			m.b[l][i] = unitFloat(&s) * weightScale
		}
	}
	return m
}

// Input writes item k of the job with the given seed into dst (len Dim).
func Input(jobSeed uint64, item uint32, dst []float32) {
	s := jobSeed ^ (uint64(item)+1)*0x9E3779B97F4A7C15
	for i := range dst[:Dim] {
		dst[i] = unitFloat(&s)
	}
}

// Infer runs x through every layer and returns the checksum of the output.
// x and tmp must have length Dim; both are overwritten.
func (m *Model) Infer(x, tmp []float32) float32 {
	x, tmp = x[:Dim], tmp[:Dim]
	for l := range Layers {
		w, b := m.w[l], m.b[l]
		for i := range Dim {
			row := w[i*Dim : (i+1)*Dim]
			acc := b[i]
			for j, xj := range x {
				acc += float32(row[j] * xj)
			}
			tmp[i] = acc / (1 + abs32(acc))
		}
		x, tmp = tmp, x
	}
	var sum float32
	for _, v := range x {
		sum += v
	}
	return sum
}

// Processor computes item ranges with an emulated speed. It keeps scratch
// buffers, so each goroutine needs its own.
type Processor struct {
	m      *Model
	x, tmp []float32
	debt   float64 // fractional extra work carried between items
	sink   float32 // keeps the discarded extra work observable
}

func NewProcessor(m *Model) *Processor {
	return &Processor{m: m, x: make([]float32, Dim), tmp: make([]float32, Dim)}
}

// Run computes the checksums of items [begin, end) of a job into out.
//
// factor ≥ 1 emulates a slower machine: for every item, the real result is
// computed once and then (factor − 1) times as much identical work is done and
// thrown away. Results never depend on factor.
func (p *Processor) Run(jobSeed uint64, begin, end uint32, factor float64, out []float32) {
	extra := max(factor-1, 0)
	for k := begin; k < end; k++ {
		Input(jobSeed, k, p.x)
		out[k-begin] = p.m.Infer(p.x, p.tmp)
		for p.debt += extra; p.debt >= 1; p.debt-- {
			Input(jobSeed, k, p.x)
			p.sink += p.m.Infer(p.x, p.tmp)
		}
	}
}

// Benchmark measures single-thread throughput in items per second over about d.
func Benchmark(m *Model, d time.Duration) float64 {
	p := NewProcessor(m)
	out := make([]float32, 16)
	start := time.Now()
	items := 0
	for seed := uint64(1); time.Since(start) < d; seed++ {
		p.Run(seed, 0, 16, 1, out)
		items += 16
	}
	return float64(items) / time.Since(start).Seconds()
}

// splitmix64 is a small, well-mixed, portable PRNG.
func splitmix64(s *uint64) uint64 {
	*s += 0x9E3779B97F4A7C15
	z := *s
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

// unitFloat returns a value in [-1, 1) with 24 bits of precision, exactly
// representable as float32.
func unitFloat(s *uint64) float32 {
	return float32(int32(splitmix64(s)>>40)-(1<<23)) / (1 << 23)
}

func abs32(x float32) float32 { return math.Float32frombits(math.Float32bits(x) &^ (1 << 31)) }
