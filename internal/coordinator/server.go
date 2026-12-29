package coordinator

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/dashboard"
	"github.com/HSley13/shardline/internal/eventlog"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/showcase"
	"github.com/HSley13/shardline/internal/webjoin"
)

// Run listens on the configured addresses and serves until ctx ends.
func Run(ctx context.Context, cfg config.Coordinator, log *slog.Logger) error {
	lis, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	httpLis, err := net.Listen("tcp", cfg.DashboardAddr)
	if err != nil {
		lis.Close()
		return err
	}
	c, err := New(cfg, log)
	if err != nil {
		lis.Close()
		httpLis.Close()
		return err
	}
	log.Info("coordinator listening", "grpc", lis.Addr().String(), "dashboard", "http://"+httpLis.Addr().String(),
		"adaptive", cfg.Adaptive, "results", cfg.ResultsDir)
	return c.Serve(ctx, lis, httpLis)
}

// Serve runs the gRPC service on lis, the dashboard on httpLis (if not nil)
// and the supervision and drift-check loops, until ctx ends.
func (c *Coordinator) Serve(ctx context.Context, lis, httpLis net.Listener) error {
	defer c.rec.Close()
	loopCtx, stopLoops := context.WithCancel(ctx)
	defer stopLoops()
	go every(loopCtx, min(500*time.Millisecond, c.cfg.Heartbeat/4), c.supervise)
	go every(loopCtx, c.cfg.CheckInterval, c.checkDrift)
	go every(loopCtx, time.Second, c.sample)

	gs := grpc.NewServer(
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second, PermitWithoutStream: true}),
		// Stop then waits for stream handlers, which record events on the way
		// out, before the recorder is closed.
		grpc.WaitForHandlers(true),
	)
	pb.RegisterCoordinatorServer(gs, c)

	errc := make(chan error, 2)
	go func() { errc <- gs.Serve(lis) }()
	var hs *http.Server
	if httpLis != nil {
		runner := showcase.New(c)
		c.SetBeforeLifecycle(runner.Stop)
		defer runner.Stop()
		opts := dashboard.Options{Auth: c.auth, Showcase: runner}
		// With a join code, workers can also join through the dashboard's
		// address, over a WebSocket (see webjoin); gs.Stop closes the listener.
		if c.cfg.JoinToken != "" {
			web := webjoin.NewListener()
			go gs.Serve(web)
			opts.Join = web
		}
		hs = &http.Server{Handler: dashboard.Handler(c, opts), ReadHeaderTimeout: 5 * time.Second}
		go func() {
			if err := hs.Serve(httpLis); !errors.Is(err, http.ErrServerClosed) {
				errc <- err
			}
		}()
	}

	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	if hs != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		hs.Shutdown(sctx)
		cancel()
	}
	// Worker streams never end on their own, so a graceful stop would hang.
	gs.Stop()
	return err
}

func every(ctx context.Context, d time.Duration, f func(time.Time)) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		select {
		case now := <-t.C:
			f(now)
		case <-ctx.Done():
			return
		}
	}
}

func (c *Coordinator) GetState(context.Context, *pb.Empty) (*pb.ClusterState, error) {
	return c.State(), nil
}

func (c *Coordinator) Control(_ context.Context, req *pb.ControlRequest) (*pb.Empty, error) {
	if !tokenOK(c.cfg.AdminToken, req.AdminToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid admin token")
	}
	if err := c.ControlWorker(req.WorkerName, req.Control); err != nil {
		return nil, err
	}
	return &pb.Empty{}, nil
}

func (c *Coordinator) Lifecycle(_ context.Context, req *pb.LifecycleRequest) (*pb.Empty, error) {
	if !tokenOK(c.cfg.AdminToken, req.AdminToken) {
		return nil, status.Error(codes.PermissionDenied, "invalid admin token")
	}
	switch req.Action {
	case pb.LifecycleRequest_START:
		if err := c.Start(); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	default:
		c.Standby("requested")
	}
	return &pb.Empty{}, nil
}

// ControlWorker sends a fault-injection action to the named worker.
func (c *Coordinator) ControlWorker(name string, ctl *pb.WorkerControl) error {
	if ctl == nil {
		return status.Error(codes.InvalidArgument, "missing control action")
	}
	c.mu.Lock()
	var target *worker
	for _, w := range c.workers {
		if w.name == name && w.open() {
			target = w
		}
	}
	c.mu.Unlock()
	if target == nil || !target.enqueue(&pb.CoordinatorMessage{Msg: &pb.CoordinatorMessage_Control{Control: ctl}}) {
		return status.Errorf(codes.NotFound, "no connected worker named %q", name)
	}
	// Logged so every viewer can see what was done and line up what followed.
	detail := "action=" + ctl.Action.String()
	if ctl.Action == pb.WorkerControl_SLOW || ctl.Action == pb.WorkerControl_FAST {
		detail += " factor=" + strconv.FormatFloat(ctl.Factor, 'g', -1, 64)
	}
	c.mu.Lock()
	c.rec.Event(eventlog.Control, name, c.epoch, detail)
	c.mu.Unlock()
	c.log.Info("control sent", "worker", name, "action", ctl.Action.String(), "factor", ctl.Factor)
	return nil
}
