// Package dashboard serves the coordinator's web interface: one embedded
// page, a JSON snapshot, a Server-Sent Events stream of snapshots, CSV
// downloads and an allow-list of actions (fault injection, showcase
// scenarios, mode switch, reset). Everything except the page itself, sign-in
// and a health check requires a signed-in user. Nothing else on the host is
// reachable through it.
package dashboard

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/HSley13/shardline/internal/auth"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/showcase"
)

//go:embed web/index.html
var page []byte

const (
	pushEvery      = 500 * time.Millisecond
	snapshotEvents = 60
	snapshotJobs   = 20 // the latency chart uses History; these feed the tile and table
)

// downloads are the only files the dashboard serves from the results directory.
var downloads = map[string]string{
	"events.csv":     "text/csv",
	"throughput.csv": "text/csv",
	"config.json":    "application/json",
}

// Source is what the dashboard reads from and acts on (the coordinator).
type Source interface {
	State() *pb.ClusterState
	Events(n int) []eventlog.Event
	Jobs(n int) []eventlog.Job
	History() []eventlog.Sample
	ControlWorker(name string, ctl *pb.WorkerControl) error
	SetAdaptive(on bool)
	SetStealing(on bool)
	Reset()
	ResultsDir() string
	Start() error          // begin a fresh run
	Standby(reason string) // pause jobs until the next Start
	Touch()                // someone is watching (delays idle standby)
	// The AI at work: the latest job's classified images, and one image sent
	// to every worker. Both return JSON-encodable values.
	Digits() any
	ClassifyImage(ctx context.Context, img []byte) (any, error)
}

type Options struct {
	// Auth holds the user accounts; every data and action endpoint requires
	// a signed-in user.
	Auth *auth.Service
	// Showcase runs the scripted scenarios; nil hides them.
	Showcase *showcase.Runner
	// Join, when set, is served at /join without an account: workers joining
	// over the web authenticate with the coordinator's join code instead.
	Join http.Handler
}

var jsonOpts = protojson.MarshalOptions{EmitUnpopulated: true}

type showcaseView struct {
	Catalog []showcase.Info  `json:"catalog"`
	Status  showcase.Status  `json:"status"`
	Last    *showcase.Result `json:"last"`
}

type snapshot struct {
	Now      int64             `json:"now"`
	State    json.RawMessage   `json:"state"`
	Events   []eventlog.Event  `json:"events"`
	Jobs     []eventlog.Job    `json:"jobs"`
	History  []eventlog.Sample `json:"history"`
	User     string            `json:"user"` // the signed-in user
	Showcase *showcaseView     `json:"showcase,omitempty"`
}

type handler struct {
	src  Source
	opts Options
}

func Handler(src Source, opts Options) http.Handler {
	h := &handler{src: src, opts: opts}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(page)
	})
	// Public: the page, account endpoints and a health check.
	mux.HandleFunc("GET /healthz", h.healthz)
	if opts.Join != nil {
		mux.Handle("GET /join", opts.Join)
	}
	mux.HandleFunc("GET /api/me", h.me)
	mux.HandleFunc("POST /api/register", h.register)
	mux.HandleFunc("POST /api/login", h.login)
	mux.HandleFunc("POST /api/logout", h.logout)
	// Everything else needs a signed-in user.
	mux.HandleFunc("POST /api/account/delete", h.requireUser(h.deleteAccount))
	mux.HandleFunc("GET /api/state", h.requireUser(h.state))
	mux.HandleFunc("GET /events", h.requireUser(h.stream))
	mux.HandleFunc("GET /api/download/{file}", h.requireUser(h.download))
	mux.HandleFunc("POST /api/control", h.requireUser(h.control))
	mux.HandleFunc("POST /api/scenario", h.requireUser(h.scenario))
	mux.HandleFunc("POST /api/scenario/stop", h.requireUser(h.scenarioStop))
	mux.HandleFunc("POST /api/mode", h.requireUser(h.mode))
	mux.HandleFunc("POST /api/reset", h.requireUser(h.reset))
	mux.HandleFunc("POST /api/cluster", h.requireUser(h.cluster))
	mux.HandleFunc("GET /api/digits", h.requireUser(h.digits))
	mux.HandleFunc("POST /api/classify", h.requireUser(h.classify))
	return mux
}

func (h *handler) snapshot(user string) ([]byte, error) {
	st, err := jsonOpts.Marshal(h.src.State())
	if err != nil {
		return nil, err
	}
	s := snapshot{
		Now:     time.Now().UnixMilli(),
		State:   st,
		Events:  nonNil(h.src.Events(snapshotEvents)),
		Jobs:    nonNil(h.src.Jobs(snapshotJobs)),
		History: nonNil(h.src.History()),
		User:    user,
	}
	if sc := h.opts.Showcase; sc != nil {
		s.Showcase = &showcaseView{Catalog: sc.Catalog(), Status: sc.Status(), Last: sc.Last()}
	}
	return json.Marshal(s)
}

func (h *handler) state(w http.ResponseWriter, r *http.Request) {
	b, err := h.snapshot(userFrom(r))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func (h *handler) digits(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.src.Digits())
}

// classify sends a digit drawn on the page to every worker. The response has
// each worker's answer and the model's probability for every digit.
func (h *handler) classify(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pixels []int `json:"pixels"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Pixels) != kernel.Digits.Dim() {
		http.Error(w, "pixels must hold 64 values", http.StatusBadRequest)
		return
	}
	img := make([]byte, len(req.Pixels))
	for i, v := range req.Pixels {
		if v < 0 || v > 16 {
			http.Error(w, "pixel values must be 0–16", http.StatusBadRequest)
			return
		}
		img[i] = byte(v)
	}
	answers, err := h.src.ClassifyImage(r.Context(), img)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"answers": answers, "scores": kernel.NewProcessor(kernel.Default).Scores(img)})
}

func (h *handler) stream(w http.ResponseWriter, r *http.Request) {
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
		h.src.Touch()
		b, err := h.snapshot(userFrom(r))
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
}

func (h *handler) download(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	ctype, ok := downloads[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	b, err := os.ReadFile(filepath.Join(h.src.ResultsDir(), name))
	if err != nil {
		http.Error(w, "not available yet", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="shardline-%s"`, name))
	w.Write(b)
}

// action decodes a JSON action body into v, writing the error response
// itself; it reports whether to proceed. The caller is already signed in.
func (h *handler) action(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSON(w, r, v)
}

func (h *handler) control(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Worker string  `json:"worker"`
		Action string  `json:"action"`
		Factor float64 `json:"factor"`
	}
	if !h.action(w, r, &req) {
		return
	}
	action, ok := pb.WorkerControl_Action_value[req.Action]
	if !ok {
		http.Error(w, fmt.Sprintf("unknown action %q", req.Action), http.StatusBadRequest)
		return
	}
	ctl := &pb.WorkerControl{Action: pb.WorkerControl_Action(action), Factor: req.Factor}
	if (ctl.Action == pb.WorkerControl_SLOW || ctl.Action == pb.WorkerControl_FAST) && req.Factor < 1 {
		http.Error(w, "slow and fast need a factor ≥ 1", http.StatusBadRequest)
		return
	}
	if err := h.src.ControlWorker(req.Worker, ctl); err != nil {
		code := http.StatusBadRequest
		if status.Code(err) == codes.NotFound {
			code = http.StatusNotFound
		}
		http.Error(w, status.Convert(err).Message(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) scenario(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !h.action(w, r, &req) {
		return
	}
	if h.opts.Showcase == nil {
		http.NotFound(w, r)
		return
	}
	switch err := h.opts.Showcase.Start(req.Name); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, showcase.ErrUnknown):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default: // busy, or too few workers
		http.Error(w, err.Error(), http.StatusConflict)
	}
}

func (h *handler) scenarioStop(w http.ResponseWriter, r *http.Request) {
	var req struct {
	}
	if !h.action(w, r, &req) {
		return
	}
	if h.opts.Showcase != nil {
		h.opts.Showcase.Stop()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) mode(w http.ResponseWriter, r *http.Request) {
	// Either switch may be sent alone.
	var req struct {
		Adaptive *bool `json:"adaptive"`
		Stealing *bool `json:"stealing"`
	}
	if !h.action(w, r, &req) {
		return
	}
	if req.Adaptive == nil && req.Stealing == nil {
		http.Error(w, "set adaptive or stealing", http.StatusBadRequest)
		return
	}
	if h.busy(w) {
		return
	}
	if req.Adaptive != nil {
		h.src.SetAdaptive(*req.Adaptive)
	}
	if req.Stealing != nil {
		h.src.SetStealing(*req.Stealing)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) reset(w http.ResponseWriter, r *http.Request) {
	var req struct {
	}
	if !h.action(w, r, &req) {
		return
	}
	if h.busy(w) {
		return
	}
	h.src.Reset()
	w.WriteHeader(http.StatusNoContent)
}

// cluster starts a fresh run or puts the cluster on standby.
func (h *handler) cluster(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"` // "start" or "standby"
	}
	if !h.action(w, r, &req) {
		return
	}
	switch req.Action {
	case "start":
		if err := h.src.Start(); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	case "standby":
		h.src.Standby("requested from the dashboard")
	default:
		http.Error(w, fmt.Sprintf("unknown action %q", req.Action), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// busy refuses manual mode changes and resets while a scenario is running,
// so they cannot skew its measurements.
func (h *handler) busy(w http.ResponseWriter) bool {
	if h.opts.Showcase != nil && h.opts.Showcase.Status().Running {
		http.Error(w, showcase.ErrBusy.Error(), http.StatusConflict)
		return true
	}
	return false
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
