// Package metrics holds the per-worker throughput window.
package metrics

// Window keeps the last K samples and reports their mean.
type Window struct {
	buf  []float64
	next int
	n    int
	sum  float64
}

func NewWindow(k int) *Window { return &Window{buf: make([]float64, max(k, 1))} }

func (w *Window) Add(x float64) {
	if w.n == len(w.buf) {
		w.sum -= w.buf[w.next]
	} else {
		w.n++
	}
	w.buf[w.next] = x
	w.sum += x
	w.next = (w.next + 1) % len(w.buf)
}

// Mean returns the mean of the samples held, or 0 if there are none.
func (w *Window) Mean() float64 {
	if w.n == 0 {
		return 0
	}
	return w.sum / float64(w.n)
}

func (w *Window) Len() int { return w.n }
