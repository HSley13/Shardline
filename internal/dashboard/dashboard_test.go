package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

type fakeSource struct{ sent []string }

func (f *fakeSource) State() *pb.ClusterState {
	return &pb.ClusterState{PlanEpoch: 3, Adaptive: true, Workers: []*pb.WorkerInfo{{WorkerId: 1, Name: "fast", AssignedRatio: 1}}}
}
func (f *fakeSource) Events(int) []eventlog.Event {
	return []eventlog.Event{{Type: eventlog.Reshard, Epoch: 3, Details: "reason=DRIFT"}}
}
func (f *fakeSource) Jobs(int) []eventlog.Job { return nil }
func (f *fakeSource) History() []eventlog.Sample {
	return []eventlog.Sample{{UnixMs: 1, ItemsPerS: map[string]float64{"fast": 2000}}}
}
func (f *fakeSource) ControlWorker(name string, ctl *pb.WorkerControl) error {
	if name != "fast" {
		return status.Error(codes.NotFound, "no such worker")
	}
	f.sent = append(f.sent, ctl.Action.String())
	return nil
}

func TestPageAndState(t *testing.T) {
	srv := httptest.NewServer(Handler(&fakeSource{}, Options{}))
	defer srv.Close()

	res, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("GET / = %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}

	res, err = http.Get(srv.URL + "/api/state")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var s struct {
		State struct {
			PlanEpoch string `json:"planEpoch"`
			Workers   []struct{ Name string }
		}
		Events  []eventlog.Event
		Jobs    []eventlog.Job
		Control string
	}
	if err := json.NewDecoder(res.Body).Decode(&s); err != nil {
		t.Fatal(err)
	}
	if s.State.PlanEpoch != "3" || len(s.State.Workers) != 1 || len(s.Events) != 1 || s.Jobs == nil || s.Control != "open" {
		t.Fatalf("snapshot = %+v", s)
	}
}

func TestEventStreamSendsSnapshots(t *testing.T) {
	srv := httptest.NewServer(Handler(&fakeSource{}, Options{}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/events", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	got := 0
	for sc.Scan() && got < 2 {
		if line := sc.Text(); strings.HasPrefix(line, "data: {") {
			got++
		}
	}
	if got < 2 {
		t.Fatalf("received %d snapshots, want 2", got)
	}
}

func post(t *testing.T, url, contentType, body string) int {
	t.Helper()
	res, err := http.Post(url+"/api/control", contentType, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func TestControl(t *testing.T) {
	src := &fakeSource{}
	srv := httptest.NewServer(Handler(src, Options{AdminToken: "secret"}))
	defer srv.Close()
	const j = "application/json"
	cases := []struct {
		name, ct, body string
		want           int
	}{
		{"wrong token", j, `{"worker":"fast","action":"HEAL","token":"nope"}`, http.StatusForbidden},
		{"form post refused", "application/x-www-form-urlencoded", `worker=fast`, http.StatusUnsupportedMediaType},
		{"unknown action", j, `{"worker":"fast","action":"EXPLODE","token":"secret"}`, http.StatusBadRequest},
		{"slow without factor", j, `{"worker":"fast","action":"SLOW","token":"secret"}`, http.StatusBadRequest},
		{"unknown worker", j, `{"worker":"ghost","action":"HEAL","token":"secret"}`, http.StatusNotFound},
		{"ok", j, `{"worker":"fast","action":"SLOW","factor":3,"token":"secret"}`, http.StatusNoContent},
	}
	for _, c := range cases {
		if got := post(t, srv.URL, c.ct, c.body); got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
	}
	if len(src.sent) != 1 || src.sent[0] != "SLOW" {
		t.Fatalf("actions reaching the source: %v", src.sent)
	}
}
