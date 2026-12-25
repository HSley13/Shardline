package launcher

import (
	"bytes"
	"testing"
)

func TestPrefixWriterEmitsWholeLines(t *testing.T) {
	var out bytes.Buffer
	p := &prefixWriter{prefix: "w1 | ", out: &syncWriter{w: &out}}
	p.Write([]byte("hel"))
	if out.Len() != 0 {
		t.Fatalf("partial line was written: %q", out.String())
	}
	p.Write([]byte("lo\nsecond\nthi"))
	if got, want := out.String(), "w1 | hello\nw1 | second\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
