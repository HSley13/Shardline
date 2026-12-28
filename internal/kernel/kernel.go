// Package kernel is Shardline's inference workload: a trained neural network
// (64 → 1024 → 512 → 10, ReLU) that recognises handwritten digits. The model
// and its held-out test images are embedded in the binary (see
// tools/train_digits.py), so every node can run and verify any job.
//
// A job's items are test images, picked deterministically from the job seed;
// an item's result is the predicted digit. Predictions are bit-identical on
// every architecture, so any node's output can be verified by any other:
//   - every product is rounded with an explicit float32 conversion, which the
//     Go spec guarantees prevents fusing a*b+c into one FMA instruction (arm64
//     would otherwise fuse and amd64 would not);
//   - ReLU and argmax are exact, and ties go to the lowest digit.
package kernel

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"math"
	"time"
)

//go:embed model/digits.bin
var modelBin []byte

//go:embed model/digits_test.bin
var dataBin []byte

// RefItemsPerSecond is the single-thread throughput that maps to speed_score
// 100 when a worker measures itself with --speed auto (about an Apple M1 core).
const RefItemsPerSecond = 1800

type layer struct {
	in, out int
	w       []float32 // out × in, one row per output neuron
	b       []float32
}

// Model is a trained fully connected network.
type Model struct{ layers []layer }

// Dataset holds the held-out test images (8×8, pixel values 0–16) and labels.
type Dataset struct {
	dim    int
	pixels []uint8
	labels []uint8
}

// Default is the model every node uses; Digits is the image set jobs draw from.
var (
	Default = mustLoadModel(modelBin)
	Digits  = mustLoadDataset(dataBin)
)

func mustLoadModel(b []byte) *Model {
	r := reader{b: b}
	if r.str(4) != "SHDM" || r.u32() != 1 {
		panic("kernel: bad model file")
	}
	m := &Model{}
	for range r.u32() {
		l := layer{in: int(r.u32()), out: int(r.u32())}
		l.w, l.b = r.f32s(l.in*l.out), r.f32s(l.out)
		m.layers = append(m.layers, l)
	}
	if r.err != nil || len(m.layers) == 0 {
		panic(fmt.Sprintf("kernel: bad model file: %v", r.err))
	}
	return m
}

func mustLoadDataset(b []byte) *Dataset {
	r := reader{b: b}
	if r.str(4) != "SHDD" || r.u32() != 1 {
		panic("kernel: bad dataset file")
	}
	n, dim := int(r.u32()), int(r.u32())
	d := &Dataset{dim: dim, pixels: r.bytes(n * dim), labels: r.bytes(n)}
	if r.err != nil || n == 0 {
		panic(fmt.Sprintf("kernel: bad dataset file: %v", r.err))
	}
	return d
}

// Len is the number of test images.
func (d *Dataset) Len() int { return len(d.labels) }

// Dim is the number of inputs per image.
func (d *Dataset) Dim() int { return d.dim }

// index maps (job seed, item) to a test image, so consecutive items of a job
// are consecutive images, starting at a seed-dependent offset.
func (d *Dataset) index(jobSeed uint64, item uint32) int {
	n := uint64(d.Len())
	return int((jobSeed%n + uint64(item)) % n)
}

// Input writes the pixels of item k of a job, scaled to [0, 1], into dst.
func Input(jobSeed uint64, item uint32, dst []float32) {
	d := Digits
	px := d.pixels[d.index(jobSeed, item)*d.dim:][:d.dim]
	for i, v := range px {
		dst[i] = float32(v) / 16 // exact: a power of two
	}
}

// Pixels returns a copy of the raw pixels (0–16) of item k of a job.
func Pixels(jobSeed uint64, item uint32) []byte {
	d := Digits
	return append([]byte(nil), d.pixels[d.index(jobSeed, item)*d.dim:][:d.dim]...)
}

// Label is the true digit of item k of a job.
func Label(jobSeed uint64, item uint32) int {
	return int(Digits.labels[Digits.index(jobSeed, item)])
}

// Accuracy is the fraction of a job's predictions, for items [0, len(preds)),
// that match the true labels.
func Accuracy(jobSeed uint64, preds []float32) float64 {
	if len(preds) == 0 {
		return 0
	}
	ok := 0
	for k, p := range preds {
		if int(p) == Label(jobSeed, uint32(k)) {
			ok++
		}
	}
	return float64(ok) / float64(len(preds))
}

// Processor runs the model on item ranges with an emulated speed. It keeps
// scratch buffers, so each goroutine needs its own.
type Processor struct {
	m    *Model
	x    []float32
	acts [][]float32 // one activation buffer per layer
	debt float64     // fractional extra work carried between items
	sink float32     // keeps the discarded extra work observable
}

func NewProcessor(m *Model) *Processor {
	p := &Processor{m: m, x: make([]float32, m.layers[0].in)}
	for _, l := range m.layers {
		p.acts = append(p.acts, make([]float32, l.out))
	}
	return p
}

// infer classifies p.x and returns the predicted digit.
func (p *Processor) infer() int {
	in := p.x
	last := len(p.m.layers) - 1
	for li, l := range p.m.layers {
		out := p.acts[li]
		for o := range l.out {
			row := l.w[o*l.in : (o+1)*l.in]
			acc := l.b[o]
			for i, v := range in {
				acc += float32(row[i] * v)
			}
			if li < last && acc < 0 {
				acc = 0 // ReLU on hidden layers
			}
			out[o] = acc
		}
		in = out
	}
	best := 0
	for c, v := range in {
		if v > in[best] {
			best = c
		}
	}
	return best
}

// Run classifies items [begin, end) of a job and writes the predicted digits
// (as float32) into out.
//
// factor ≥ 1 emulates a slower machine: for every item, the real prediction is
// made once and then (factor − 1) times as much identical work is done and
// thrown away. Results never depend on factor.
func (p *Processor) Run(jobSeed uint64, begin, end uint32, factor float64, out []float32) {
	extra := max(factor-1, 0)
	for k := begin; k < end; k++ {
		Input(jobSeed, k, p.x)
		out[k-begin] = float32(p.infer())
		for p.debt += extra; p.debt >= 1; p.debt-- {
			p.sink += float32(p.infer())
		}
	}
}

// Classify predicts the digit in one 8×8 image (64 pixels, 0–16), with the
// same emulated speed as Run.
func (p *Processor) Classify(img []byte, factor float64) int {
	for i, v := range img[:len(p.x)] {
		p.x[i] = float32(v) / 16
	}
	digit := p.infer()
	for p.debt += max(factor-1, 0); p.debt >= 1; p.debt-- {
		p.sink += float32(p.infer())
	}
	return digit
}

// Scores returns the model's probability for each digit (softmax of the
// outputs) for one 8×8 image.
func (p *Processor) Scores(img []byte) []float64 {
	p.Classify(img, 1)
	out := p.acts[len(p.acts)-1]
	top := out[0]
	for _, v := range out {
		top = max(top, v)
	}
	probs := make([]float64, len(out))
	var sum float64
	for i, v := range out {
		probs[i] = math.Exp(float64(v - top))
		sum += probs[i]
	}
	for i := range probs {
		probs[i] /= sum
	}
	return probs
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

// reader decodes the little-endian model and dataset files.
type reader struct {
	b   []byte
	err error
}

func (r *reader) take(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.b) {
		if r.err == nil {
			r.err = fmt.Errorf("truncated file")
		}
		return make([]byte, max(n, 0))
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}

func (r *reader) str(n int) string   { return string(r.take(n)) }
func (r *reader) u32() uint32        { return binary.LittleEndian.Uint32(r.take(4)) }
func (r *reader) bytes(n int) []byte { return r.take(n) }

func (r *reader) f32s(n int) []float32 {
	raw := r.take(4 * n)
	out := make([]float32, n)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	return out
}
