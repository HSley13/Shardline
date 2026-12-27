// Package client submits jobs to the coordinator, verifies their results by
// recomputing items locally and records per-job metrics.
package client

import (
	"context"
	"encoding/csv"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/kernel"
	"github.com/HSley13/shardline/internal/pb"
)

const (
	jobTimeout   = 2 * time.Minute
	samplePct    = 0.05
	waitLogEvery = 5 * time.Second
)

// Run submits cfg.Jobs jobs (forever if 0) one after another. It returns an
// error if any job failed or did not verify.
func Run(ctx context.Context, cfg config.Client, log *slog.Logger) error {
	conn, err := grpc.NewClient(cfg.CoordinatorAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	cli := pb.NewCoordinatorClient(conn)

	rec, err := newRecorder(cfg.ResultsDir)
	if err != nil {
		return err
	}
	defer rec.close()

	rng := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 0))
	var done, failed int
	var lastWaitLog time.Time
	for cfg.Jobs == 0 || done < cfg.Jobs {
		if ctx.Err() != nil {
			break
		}
		seed := rng.Uint64()
		submitted := time.Now()
		jctx, cancel := context.WithTimeout(ctx, jobTimeout)
		res, err := cli.SubmitJob(jctx, &pb.JobRequest{
			JobSeed:      seed,
			NumItems:     uint32(cfg.Items),
			PayloadBytes: uint32(cfg.PayloadBytes),
		})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			// No workers yet, or the coordinator is not up: wait, don't count it.
			if status.Code(err) == codes.Unavailable {
				if time.Since(lastWaitLog) > waitLogEvery {
					log.Info("waiting for the coordinator and workers", "reason", status.Convert(err).Message())
					lastWaitLog = time.Now()
				}
				sleep(ctx, time.Second)
				continue
			}
			done++
			failed++
			log.Warn("job failed", "err", err)
			rec.write(0, submitted, msSince(submitted), cfg.Items, 0, "failed", 0, 0)
			continue
		}

		done++
		latency := msSince(submitted)
		checked, verr := Verify(res.Checksums, seed, cfg.Items, cfg.Verify, rng)
		outcome := "ok"
		switch {
		case verr != nil:
			failed++
			outcome = "mismatch"
			log.Error("job result did not verify", "job", res.JobId, "err", verr)
		case cfg.Verify == "none":
			outcome = "skipped"
		}
		rec.write(res.JobId, submitted, latency, cfg.Items, res.PlanEpoch, outcome, res.ReassignedChunks, res.Accuracy)
		log.Info("job done", "job", res.JobId, "latency_ms", round1(latency), "epoch", res.PlanEpoch, "accuracy", round1(100*res.Accuracy),
			"chunks", len(res.Timings), "verified_items", checked, "result", outcome)
		if cfg.Interval > 0 {
			sleep(ctx, cfg.Interval)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d jobs failed or did not verify", failed, done)
	}
	return nil
}

// Verify recomputes items of a job locally and compares them bit for bit.
// mode "all" checks every item, "sample" a random 5 % (at least one), "none"
// nothing. It returns how many items were checked.
func Verify(got []float32, seed uint64, n int, mode string, rng *rand.Rand) (int, error) {
	if len(got) != n {
		return 0, fmt.Errorf("result has %d items, want %d", len(got), n)
	}
	var idx []uint32
	switch mode {
	case "none":
		return 0, nil
	case "all":
		idx = make([]uint32, n)
		for i := range idx {
			idx[i] = uint32(i)
		}
	default:
		k := max(1, int(samplePct*float64(n)))
		idx = make([]uint32, k)
		for i := range idx {
			idx[i] = uint32(rng.IntN(n))
		}
	}
	p := kernel.NewProcessor(kernel.Default)
	one := make([]float32, 1)
	for _, k := range idx {
		p.Run(seed, k, k+1, 1, one)
		if one[0] != got[k] {
			return 0, fmt.Errorf("item %d: got %v, want %v", k, got[k], one[0])
		}
	}
	return len(idx), nil
}

// recorder writes jobs.csv.
type recorder struct {
	f *os.File
	w *csv.Writer
}

func newRecorder(dir string) (*recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.Create(filepath.Join(dir, "jobs.csv"))
	if err != nil {
		return nil, err
	}
	r := &recorder{f: f, w: csv.NewWriter(f)}
	r.w.Write([]string{"job_id", "t_submit_ms", "latency_ms", "items", "epoch", "result", "reassigned_chunks", "accuracy"})
	r.w.Flush()
	return r, nil
}

func (r *recorder) write(jobID uint64, submitted time.Time, latency float64, items int, epoch uint64, result string, reassigned uint32, accuracy float64) {
	r.w.Write([]string{
		strconv.FormatUint(jobID, 10),
		strconv.FormatInt(submitted.UnixMilli(), 10),
		strconv.FormatFloat(latency, 'f', 2, 64),
		strconv.Itoa(items),
		strconv.FormatUint(epoch, 10),
		result,
		strconv.FormatUint(uint64(reassigned), 10),
		strconv.FormatFloat(accuracy, 'f', 4, 64),
	})
	r.w.Flush()
}

func (r *recorder) close() {
	r.w.Flush()
	r.f.Close()
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }
func round1(x float64) float64    { return float64(int(x*10+0.5)) / 10 }
