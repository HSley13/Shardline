// Package launcher implements "shardline local": it runs a coordinator, the
// workers and a client as child processes of the same executable, so a whole
// cluster runs on one machine without Docker.
package launcher

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/HSley13/shardline/internal/config"
)

const coordinatorStartup = 10 * time.Second

type launcher struct {
	exe string
	cfg config.Local
	log *slog.Logger
	out *syncWriter
}

func Run(ctx context.Context, cfg config.Local, log *slog.Logger) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	l := &launcher{exe: exe, cfg: cfg, log: log, out: &syncWriter{w: os.Stderr}}

	// Workers and the client stop first, so they leave the coordinator
	// cleanly; the coordinator stops last.
	coordCtx, stopCoord := context.WithCancel(context.WithoutCancel(ctx))
	ctx, cancel := context.WithCancel(ctx)
	var wg, coordWG sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		stopCoord()
		coordWG.Wait()
	}()

	coordDone := make(chan error, 1)
	coord := l.command(coordCtx, "coordinator", "coordinator",
		"--listen", cfg.ListenAddr,
		"--dashboard", cfg.DashboardAddr,
		"--results", cfg.ResultsDir,
		// Accounts live next to the run folders, so they persist across runs.
		"--users", filepath.Join(filepath.Dir(cfg.ResultsDir), "users.json"),
		"--adaptive="+strconv.FormatBool(cfg.Adaptive))
	if err := coord.Start(); err != nil {
		return err
	}
	coordWG.Go(func() { coordDone <- coord.Wait() })
	if err := waitListening(ctx, cfg.ListenAddr, coordDone); err != nil {
		return err
	}
	log.Info("cluster starting", "dashboard", "http://"+cfg.DashboardAddr, "workers", len(cfg.Workers), "results", cfg.ResultsDir)

	for _, spec := range cfg.Workers {
		wg.Go(func() { l.superviseWorker(ctx, spec) })
	}

	clientDone := make(chan error, 1)
	client := l.command(ctx, "client", "client",
		"--coordinator", cfg.ListenAddr,
		"--jobs", strconv.Itoa(cfg.Jobs),
		"--items", strconv.Itoa(cfg.Items),
		"--results", cfg.ResultsDir)
	if err := client.Start(); err != nil {
		return err
	}
	wg.Go(func() { clientDone <- client.Wait() })

	select {
	case err := <-coordDone:
		return fmt.Errorf("coordinator exited: %v", err)
	case err := <-clientDone:
		if ctx.Err() == nil && err != nil {
			return fmt.Errorf("client: %v", err)
		}
		log.Info("client finished; stopping the cluster")
		return nil
	case <-ctx.Done():
		log.Info("stopping the cluster")
		return nil
	}
}

// superviseWorker runs one worker and, if it exits on its own (e.g. a CRASH
// action from the dashboard), restarts it after RestartAfter so the rejoin
// path can be seen.
func (l *launcher) superviseWorker(ctx context.Context, spec config.WorkerSpec) {
	for {
		cmd := l.command(ctx, spec.Name, "worker",
			"--coordinator", l.cfg.ListenAddr,
			"--name", spec.Name,
			"--speed", spec.Speed)
		err := cmd.Run()
		if ctx.Err() != nil {
			return
		}
		if l.cfg.RestartAfter <= 0 {
			l.log.Warn("worker exited", "worker", spec.Name, "err", err)
			return
		}
		l.log.Warn("worker exited; restarting", "worker", spec.Name, "err", err, "in", l.cfg.RestartAfter)
		select {
		case <-time.After(l.cfg.RestartAfter):
		case <-ctx.Done():
			return
		}
	}
}

func (l *launcher) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, l.exe, args...)
	// Stdout and stderr are copied by separate goroutines, so each needs its
	// own line buffer; syncWriter keeps their lines from interleaving.
	prefix := fmt.Sprintf("%-12s| ", name)
	cmd.Stdout = &prefixWriter{prefix: prefix, out: l.out}
	cmd.Stderr = &prefixWriter{prefix: prefix, out: l.out}
	cmd.Cancel = func() error { return interrupt(cmd.Process) }
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

// interrupt asks a child to stop gracefully. Windows has no SIGINT for child
// processes, so there it is killed.
func interrupt(p *os.Process) error {
	if runtime.GOOS == "windows" {
		return p.Kill()
	}
	return p.Signal(os.Interrupt)
}

func waitListening(ctx context.Context, addr string, exited <-chan error) error {
	deadline := time.Now().Add(coordinatorStartup)
	for time.Now().Before(deadline) {
		if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
			c.Close()
			return nil
		}
		select {
		case err := <-exited:
			return fmt.Errorf("coordinator exited during startup: %v", err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("coordinator did not start listening on %s within %v", addr, coordinatorStartup)
}

// syncWriter serializes writes from all children to one output.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// prefixWriter writes complete lines, each prefixed with the child's name.
type prefixWriter struct {
	prefix string
	out    io.Writer
	buf    []byte
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf = append(p.buf, b...)
	for {
		i := bytes.IndexByte(p.buf, '\n')
		if i < 0 {
			break
		}
		line := append([]byte(p.prefix), p.buf[:i+1]...)
		if _, err := p.out.Write(line); err != nil {
			return 0, err
		}
		p.buf = p.buf[i+1:]
	}
	return len(b), nil
}
