package coordinator_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/client"
	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/coordinator"
	"github.com/HSley13/shardline/internal/pb"
	"github.com/HSley13/shardline/internal/worker"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type cluster struct {
	t    *testing.T
	ctx  context.Context
	c    *coordinator.Coordinator
	addr string
	cfg  config.Coordinator
}

func newCluster(t *testing.T, mutate func(*config.Coordinator)) *cluster {
	t.Helper()
	cfg, err := config.ParseCoordinator(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ResultsDir = t.TempDir()
	if mutate != nil {
		mutate(&cfg)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := coordinator.New(cfg, quiet)
	go c.Serve(ctx, lis, nil)
	return &cluster{t: t, ctx: ctx, c: c, addr: lis.Addr().String(), cfg: cfg}
}

// addWorker starts an in-process worker and returns a function that stops it.
func (cl *cluster) addWorker(name string, speed float64, token string) (*worker.Worker, context.CancelFunc, chan error) {
	ctx, cancel := context.WithCancel(cl.ctx)
	w := worker.New(config.Worker{CoordinatorAddr: cl.addr, Name: name, Speed: speed, Threads: 1, JoinToken: token}, quiet)
	errc := make(chan error, 1)
	go func() { errc <- w.Run(ctx) }()
	return w, cancel, errc
}

func (cl *cluster) waitFor(what string, cond func(*pb.ClusterState) bool) *pb.ClusterState {
	cl.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := cl.c.State()
		if cond(st) {
			return st
		}
		if time.Now().After(deadline) {
			cl.t.Fatalf("timed out waiting for %s; state: %v", what, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func workers(n int) func(*pb.ClusterState) bool {
	return func(st *pb.ClusterState) bool { return len(st.Workers) == n }
}

func TestClusterBasic(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("fast", 100, "")
	cl.addWorker("medium", 50, "")
	cl.addWorker("slow", 25, "")
	st := cl.waitFor("3 workers", workers(3))

	// Static plan from declared speeds: 100:50:25 → 4/7, 2/7, 1/7.
	want := map[string]float64{"fast": 4.0 / 7, "medium": 2.0 / 7, "slow": 1.0 / 7}
	for _, w := range st.Workers {
		if math.Abs(w.AssignedRatio-want[w.Name]) > 1e-9 {
			t.Errorf("%s assigned %.4f, want %.4f", w.Name, w.AssignedRatio, want[w.Name])
		}
	}

	err := client.Run(cl.ctx, config.Client{
		CoordinatorAddr: cl.addr,
		Jobs:            20,
		Items:           35,
		Verify:          "sample", // every item is checked in TestJobResultMatchesLocalComputation
		ResultsDir:      t.TempDir(),
	}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if got := cl.c.State().JobsCompleted; got != 20 {
		t.Fatalf("jobs completed = %d, want 20", got)
	}
}

func TestSubmitWithoutWorkersIsUnavailable(t *testing.T) {
	cl := newCluster(t, nil)
	_, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 1, NumItems: 10})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err = %v, want Unavailable", err)
	}
}

func TestJobResultMatchesLocalComputation(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("a", 100, "")
	cl.addWorker("b", 100, "")
	cl.waitFor("2 workers", workers(2))
	res, err := cl.c.SubmitJob(cl.ctx, &pb.JobRequest{JobSeed: 123, NumItems: 9})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Verify(res.Checksums, 123, 9, "all", nil); err != nil {
		t.Fatal(err)
	}
	if len(res.Timings) != 2 {
		t.Fatalf("got %d chunk timings, want 2", len(res.Timings))
	}
}

func TestReconnectReplacesSessionAndReplans(t *testing.T) {
	cl := newCluster(t, nil)
	cl.addWorker("a", 100, "")
	_, stopB, _ := cl.addWorker("b", 100, "")
	st := cl.waitFor("2 workers", workers(2))
	epoch := st.PlanEpoch

	stopB()
	st = cl.waitFor("b to leave", workers(1))
	if st.Workers[0].AssignedRatio != 1 || st.PlanEpoch <= epoch {
		t.Fatalf("after leave: ratio %v epoch %d (was %d)", st.Workers[0].AssignedRatio, st.PlanEpoch, epoch)
	}

	cl.addWorker("b", 100, "")
	st = cl.waitFor("b to rejoin", workers(2))
	for _, w := range st.Workers {
		if w.AssignedRatio != 0.5 {
			t.Fatalf("after rejoin %s has ratio %v, want 0.5", w.Name, w.AssignedRatio)
		}
	}
}

func TestJoinTokenEnforced(t *testing.T) {
	cl := newCluster(t, func(c *config.Coordinator) { c.JoinToken = "secret" })
	_, _, errc := cl.addWorker("intruder", 100, "wrong")
	select {
	case err := <-errc:
		if !errors.Is(err, worker.ErrRejected) {
			t.Fatalf("err = %v, want ErrRejected", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker with a wrong token was not rejected")
	}
	cl.addWorker("member", 100, "secret")
	cl.waitFor("member to join", workers(1))
}

func TestControlSlowAndCrash(t *testing.T) {
	cl := newCluster(t, nil)
	w, _, errc := cl.addWorker("victim", 100, "")
	crashed := make(chan int, 1)
	w.SetExit(func(code int) { crashed <- code })
	cl.waitFor("victim", workers(1))

	conn, err := grpc.NewClient(cl.addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cli := pb.NewCoordinatorClient(conn)

	if _, err := cli.Control(cl.ctx, &pb.ControlRequest{WorkerName: "nobody", Control: &pb.WorkerControl{}}); status.Code(err) != codes.NotFound {
		t.Fatalf("control on unknown worker: %v, want NotFound", err)
	}
	if _, err := cli.Control(cl.ctx, &pb.ControlRequest{WorkerName: "victim", Control: &pb.WorkerControl{Action: pb.WorkerControl_CRASH}}); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-crashed:
		if code != 3 {
			t.Fatalf("exit code %d, want 3", code)
		}
	case err := <-errc:
		t.Fatalf("worker stopped instead of crashing: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("crash action never reached the worker")
	}
}
