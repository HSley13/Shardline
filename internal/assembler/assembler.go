// Package assembler collects the partial results of a job. The first value
// for each item wins, so a range computed twice after a reassignment is harmless.
package assembler

import "fmt"

type Assembler struct {
	out       []float32
	filled    []bool
	remaining int
}

func New(n int) *Assembler {
	return &Assembler{out: make([]float32, n), filled: make([]bool, n), remaining: n}
}

// Add records values for items [begin, begin+len(vals)) and reports how many
// of them were new.
func (a *Assembler) Add(begin uint32, vals []float32) (int, error) {
	end := uint64(begin) + uint64(len(vals))
	if end > uint64(len(a.out)) {
		return 0, fmt.Errorf("range [%d, %d) outside job of %d items", begin, end, len(a.out))
	}
	added := 0
	for i, v := range vals {
		k := int(begin) + i
		if a.filled[k] {
			continue
		}
		a.out[k], a.filled[k] = v, true
		added++
	}
	a.remaining -= added
	return added, nil
}

func (a *Assembler) Done() bool        { return a.remaining == 0 }
func (a *Assembler) Remaining() int    { return a.remaining }
func (a *Assembler) Result() []float32 { return a.out }
