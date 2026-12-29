// Package worker implements a Shardline worker. It dials out to the
// coordinator, keeps one Connect stream open, computes the chunks it receives
// and reconnects with exponential back-off whenever the stream breaks.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/webjoin"
)

// Version is reported to the coordinator in Hello; set by main.
var Version = "dev"

const (
	minBackoff = 500 * time.Millisecond
	maxBackoff = 8 * time.Second
	// A session that lasted this long resets the back-off.
	stableSession = 10 * time.Second
	// On shutdown the coordinator gets this long to acknowledge the half-close.
	gracefulClose = time.Second
	maxChunkItems = 1_000_000
)

// ErrRejected means the coordinator refused this worker (e.g. a bad join
// token); retrying cannot help.
var ErrRejected = errors.New("rejected by coordinator")

type Worker struct {
	cfg      config.Worker
	log      *slog.Logger
	declared float64 // speed_score reported to the coordinator
	emulate  float64 // work multiplier for an emulated speed (1 when measured)
	exit     func(code int)

	slow      atomic.Uint64 // float64 bits of the work multiplier set by SLOW or FAST (1 = normal)
	recentIPS atomic.Uint64 // float64 bits of the last chunk's items/s

	freezeMu sync.Mutex
	frozen   bool
	thawed   chan struct{} // closed when a freeze ends

	aborted   chan struct{} // closed by Abort
	abortOnce sync.Once

	ranges ranges // ranges held, which a steal can shorten
}

// New creates a worker. With cfg.Speed == 0 ("auto") it first benchmarks the
// kernel for 2 seconds to measure its speed score.
func New(cfg config.Worker, log *slog.Logger) *Worker {
	w := &Worker{cfg: cfg, log: log, exit: os.Exit, aborted: make(chan struct{})}
	if cfg.Speed > 0 {
		w.declared, w.emulate = cfg.Speed, 100/cfg.Speed
	} else {
		ips := kernel.Benchmark(kernel.Default, 2*time.Second)
		w.declared = math.Round(min(max(100*ips/kernel.RefItemsPerSecond, 1), 1000))
		w.emulate = 1
		log.Info("measured speed", "items_per_s", math.Round(ips), "speed_score", w.declared)
	}
	w.slow.Store(math.Float64bits(1))
	return w
}

// SetExit replaces os.Exit for the CRASH action (tests use this).
func (w *Worker) SetExit(f func(code int)) { w.exit = f }

// Abort drops the connection without closing it cleanly and stops Run, as if
// the process had died. Tests use it to simulate crashes.
func (w *Worker) Abort() { w.abortOnce.Do(func() { close(w.aborted) }) }

func Run(ctx context.Context, cfg config.Worker, log *slog.Logger) error {
	return New(cfg, log).Run(ctx)
}

// crashMarker records when this worker last crashed on purpose. It lives in
// the temp directory, which a restarted container keeps.
func (w *Worker) crashMarker() string {
	return filepath.Join(os.TempDir(), "shardline-crash-"+w.cfg.Name)
}

// waitAfterCrash delays the first connection after a CRASH action until
// CrashRestartDelay has passed since the crash; false if ctx ended first.
func (w *Worker) waitAfterCrash(ctx context.Context) bool {
	if w.cfg.CrashRestartDelay <= 0 {
		return true
	}
	b, err := os.ReadFile(w.crashMarker())
	if err != nil {
		return true
	}
	os.Remove(w.crashMarker())
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
	if err != nil {
		return true
	}
	wait := time.Until(at.Add(w.cfg.CrashRestartDelay))
	if wait <= 0 {
		return true
	}
	w.log.Warn("restarted after a crash; waiting before rejoining", "in", wait.Round(time.Second))
	select {
	case <-time.After(wait):
		return true
	case <-ctx.Done():
		return false
	}
}

// Run keeps a session with the coordinator open until ctx ends.
func (w *Worker) Run(ctx context.Context) error {
	if !w.waitAfterCrash(ctx) {
		return nil
	}
	backoff := minBackoff
	for {
		start := time.Now()
		err := w.session(ctx)
		select {
		case <-w.aborted:
			return nil
		default:
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, ErrRejected) {
			return err
		}
		if time.Since(start) > stableSession {
			backoff = minBackoff
		}
		w.log.Warn("disconnected from coordinator; retrying", "err", err, "in", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (w *Worker) session(ctx context.Context) error {
	target := w.cfg.CoordinatorAddr
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 5 * time.Second, PermitWithoutStream: true}),
	}
	if webjoin.IsURL(target) {
		// Join through the dashboard's address: gRPC inside a WebSocket,
		// encrypted by HTTPS when the address is https://.
		dial, err := webjoin.Dialer(target)
		if err != nil {
			return err
		}
		target = "passthrough:///" + webjoin.Path
		opts = append(opts, grpc.WithContextDialer(dial))
	}
	conn, err := grpc.NewClient(target, opts...)
	if err != nil {
		return err
	}
	defer conn.Close()

	parent := ctx
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// The stream outlives ctx briefly on shutdown so the sender can half-close
	// it: the coordinator then sees a graceful leave rather than a lost
	// connection. Abort skips that, like a crash.
	streamCtx, cancelStream := context.WithCancel(context.WithoutCancel(parent))
	defer cancelStream()
	go func() {
		select {
		case <-parent.Done():
			time.AfterFunc(gracefulClose, cancelStream)
		case <-w.aborted:
			cancel()
			cancelStream()
		case <-streamCtx.Done():
		}
	}()
	stream, err := pb.NewCoordinatorClient(conn).Connect(streamCtx)
	if err != nil {
		return err
	}
	host := w.cfg.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	err = stream.Send(&pb.WorkerMessage{Msg: &pb.WorkerMessage_Hello{Hello: &pb.Hello{
		Name:          w.cfg.Name,
		Cores:         uint32(runtime.NumCPU()),
		SpeedScore:    w.declared,
		SpeedMeasured: w.cfg.Speed == 0,
		JoinToken:     w.cfg.JoinToken,
		Version:       Version,
		Host:          host,
	}}})
	if err != nil {
		return err
	}
	first, err := stream.Recv()
	if err != nil {
		if c := status.Code(err); c == codes.PermissionDenied || c == codes.InvalidArgument {
			return fmt.Errorf("%w: %v", ErrRejected, status.Convert(err).Message())
		}
		return err
	}
	welcome := first.GetWelcome()
	if welcome == nil {
		return errors.New("coordinator did not answer with Welcome")
	}
	heartbeat := time.Duration(welcome.HeartbeatMs) * time.Millisecond
	if heartbeat <= 0 {
		heartbeat = 2 * time.Second
	}
	w.log.Info("joined cluster", "worker_id", welcome.WorkerId, "coordinator", w.cfg.CoordinatorAddr, "speed", w.declared)

	out := make(chan *pb.WorkerMessage, 64)
	chunks := make(chan *pb.Chunk, 64)
	send := func(m *pb.WorkerMessage) {
		select {
		case out <- m:
		case <-ctx.Done():
		}
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case m := <-out:
				if err := stream.Send(m); err != nil {
					cancel()
					return
				}
			case <-ctx.Done():
				if parent.Err() != nil {
					stream.CloseSend()
				}
				return
			}
		}
	})
	wg.Go(func() {
		t := time.NewTicker(heartbeat)
		defer t.Stop()
		var seq uint64
		for {
			select {
			case <-t.C:
				if w.isFrozen() {
					continue
				}
				seq++
				send(&pb.WorkerMessage{Msg: &pb.WorkerMessage_Heartbeat{Heartbeat: &pb.Heartbeat{
					Seq:             seq,
					RecentItemsPerS: math.Float64frombits(w.recentIPS.Load()),
				}}})
			case <-ctx.Done():
				return
			}
		}
	})
	for range w.cfg.Threads {
		wg.Go(func() {
			p := kernel.NewProcessor(kernel.Default)
			for {
				select {
				case ch := <-chunks:
					w.process(ctx, p, ch, send)
				case <-ctx.Done():
					return
				}
			}
		})
	}

	for {
		m, err := stream.Recv()
		if err != nil {
			cancel()
			wg.Wait()
			return err
		}
		switch msg := m.Msg.(type) {
		case *pb.CoordinatorMessage_Chunk:
			if len(msg.Chunk.Image) == 0 {
				w.ranges.add(msg.Chunk)
			}
			select {
			case chunks <- msg.Chunk:
			case <-ctx.Done():
			}
		case *pb.CoordinatorMessage_Control:
			w.control(msg.Control)
		case *pb.CoordinatorMessage_Steal:
			w.steal(msg.Steal, send)
		}
	}
}

// process computes a range and sends its result. A range of the job's items
// is computed in blocks, so a steal can cut it short (see steal).
func (w *Worker) process(ctx context.Context, p *kernel.Processor, ch *pb.Chunk, send func(*pb.WorkerMessage)) {
	key := rangeKey{ch.JobId, ch.ChunkId, ch.Attempt}
	defer w.ranges.remove(key)
	if ch.End < ch.Begin || ch.End-ch.Begin > maxChunkItems {
		w.log.Warn("ignoring malformed chunk", "job", ch.JobId, "begin", ch.Begin, "end", ch.End)
		return
	}
	if !w.waitThawed(ctx) {
		return
	}
	out := make([]float32, ch.End-ch.Begin)
	start := time.Now()
	a := w.ranges.get(key)
	if len(ch.Image) > 0 {
		// One image sent by the coordinator, e.g. a digit drawn on the dashboard.
		if len(ch.Image) != kernel.Digits.Dim() || len(out) != 1 {
			w.log.Warn("ignoring malformed image chunk", "job", ch.JobId, "pixels", len(ch.Image))
			return
		}
		out[0] = float32(p.Classify(ch.Image, w.emulate*w.slowFactor()))
		a = &activeRange{end: ch.End}
	} else {
		if a == nil { // not registered on receipt (tests call process directly)
			w.ranges.add(ch)
			a = w.ranges.get(key)
		}
		for {
			lo, hi, ok := a.claim()
			if !ok {
				break
			}
			// The speed factor is read per block, so a slowdown takes effect mid-range.
			p.Run(ch.JobSeed, lo, hi, w.emulate*w.slowFactor(), out[lo-ch.Begin:hi-ch.Begin])
			a.finished(hi - lo)
		}
	}
	ms := float64(time.Since(start).Microseconds()) / 1000
	// A freeze that started during the computation holds the result back.
	if !w.waitThawed(ctx) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done = true
	n := a.end - ch.Begin
	if ms > 0 {
		w.recentIPS.Store(math.Float64bits(float64(n) / (ms / 1000)))
	}
	send(&pb.WorkerMessage{Msg: &pb.WorkerMessage_Result{Result: &pb.ChunkResult{
		JobId:     ch.JobId,
		ChunkId:   ch.ChunkId,
		Attempt:   ch.Attempt,
		PlanEpoch: ch.PlanEpoch,
		Begin:     ch.Begin,
		End:       a.end,
		Checksums: out[:n],
		ComputeMs: ms,
	}}})
}

func (w *Worker) control(c *pb.WorkerControl) {
	w.log.Warn("control action", "action", c.Action.String(), "factor", c.Factor)
	switch c.Action {
	case pb.WorkerControl_HEAL:
		w.slow.Store(math.Float64bits(1))
		w.setFrozen(false)
	case pb.WorkerControl_SLOW:
		if c.Factor >= 1 {
			w.slow.Store(math.Float64bits(c.Factor))
		}
	case pb.WorkerControl_FAST:
		// Less emulated work per item; the kernel never goes below one real
		// prediction per item, so a worker can at most reach the machine's speed.
		if c.Factor >= 1 {
			w.slow.Store(math.Float64bits(1 / c.Factor))
		}
	case pb.WorkerControl_FREEZE:
		w.setFrozen(true)
	case pb.WorkerControl_CRASH:
		if w.cfg.CrashRestartDelay > 0 {
			os.WriteFile(w.crashMarker(), []byte(time.Now().Format(time.RFC3339Nano)), 0o644)
		}
		w.exit(3)
	}
}

func (w *Worker) slowFactor() float64 { return math.Float64frombits(w.slow.Load()) }

func (w *Worker) setFrozen(f bool) {
	w.freezeMu.Lock()
	defer w.freezeMu.Unlock()
	switch {
	case f && !w.frozen:
		w.thawed = make(chan struct{})
	case !f && w.frozen:
		close(w.thawed)
	}
	w.frozen = f
}

func (w *Worker) isFrozen() bool {
	w.freezeMu.Lock()
	defer w.freezeMu.Unlock()
	return w.frozen
}

// waitThawed blocks while the worker is frozen; false if ctx ended first.
func (w *Worker) waitThawed(ctx context.Context) bool {
	w.freezeMu.Lock()
	if !w.frozen {
		w.freezeMu.Unlock()
		return true
	}
	thawed := w.thawed
	w.freezeMu.Unlock()
	select {
	case <-thawed:
		return true
	case <-ctx.Done():
		return false
	}
}
