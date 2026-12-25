// Package dashboard serves the coordinator's web interface: one embedded
// page, a JSON snapshot, a Server-Sent Events stream of snapshots and a
// fault-injection endpoint.
package dashboard

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
)

//go:embed web/index.html
var page []byte

const (
	pushEvery      = 500 * time.Millisecond
	snapshotEvents = 60
	snapshotJobs   = 20 // the latency chart uses History; these feed the tile and table
)

// Source is what the dashboard reads from and acts on (the coordinator).
type Source interface {
	State() *pb.ClusterState
	Events(n int) []eventlog.Event
	Jobs(n int) []eventlog.Job
	History() []eventlog.Sample
	ControlWorker(name string, ctl *pb.WorkerControl) error
}

type Options struct {
	// AdminToken, when set, is required by POST /api/control; the page then
	// asks for it before showing fault-injection buttons as usable.
	AdminToken string
}

var jsonOpts = protojson.MarshalOptions{EmitUnpopulated: true}

type snapshot struct {
	Now     int64             `json:"now"`
	State   json.RawMessage   `json:"state"`
	Events  []eventlog.Event  `json:"events"`
	Jobs    []eventlog.Job    `json:"jobs"`
	History []eventlog.Sample `json:"history"`
	Control string            `json:"control"` // "open" or "token"
}

func Handler(src Source, opts Options) http.Handler {
	control := "open"
	if opts.AdminToken != "" {
		control = "token"
	}
	snap := func() ([]byte, error) {
		st, err := jsonOpts.Marshal(src.State())
		if err != nil {
			return nil, err
		}
		return json.Marshal(snapshot{
			Now:     time.Now().UnixMilli(),
			State:   st,
			Events:  nonNil(src.Events(snapshotEvents)),
			Jobs:    nonNil(src.Jobs(snapshotJobs)),
			History: nonNil(src.History()),
			Control: control,
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(page)
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		b, err := snap()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no") // keep reverse proxies from buffering the stream
		t := time.NewTicker(pushEvery)
		defer t.Stop()
		for {
			b, err := snap()
			if err != nil {
				return
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			flusher.Flush()
			select {
			case <-t.C:
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("POST /api/control", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Worker string  `json:"worker"`
			Action string  `json:"action"`
			Factor float64 `json:"factor"`
			Token  string  `json:"token"`
		}
		// Requiring a JSON body means a cross-site form post cannot trigger it.
		if r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
			return
		}
		if opts.AdminToken != "" && subtle.ConstantTimeCompare([]byte(opts.AdminToken), []byte(req.Token)) != 1 {
			http.Error(w, "invalid admin token", http.StatusForbidden)
			return
		}
		action, ok := pb.WorkerControl_Action_value[req.Action]
		if !ok {
			http.Error(w, fmt.Sprintf("unknown action %q", req.Action), http.StatusBadRequest)
			return
		}
		ctl := &pb.WorkerControl{Action: pb.WorkerControl_Action(action), Factor: req.Factor}
		if ctl.Action == pb.WorkerControl_SLOW && req.Factor < 1 {
			http.Error(w, "slow needs a factor ≥ 1", http.StatusBadRequest)
			return
		}
		if err := src.ControlWorker(req.Worker, ctl); err != nil {
			code := http.StatusBadRequest
			if status.Code(err) == codes.NotFound {
				code = http.StatusNotFound
			}
			http.Error(w, status.Convert(err).Message(), code)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
