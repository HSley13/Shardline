package client

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/pb"
)

const ctlUsage = `Usage:
  shardline ctl [flags] slow <worker> <factor>   multiply the worker's per-item work (factor ≥ 1)
  shardline ctl [flags] fast <worker> <factor>   divide it, up to the machine's real speed (factor ≥ 1)
  shardline ctl [flags] freeze <worker>          stop its heartbeats and work, keep the connection (a hang)
  shardline ctl [flags] crash <worker>           make the worker process exit
  shardline ctl [flags] heal <worker>            back to its declared speed, and unfreeze
  shardline ctl [flags] state                    print the cluster state
  shardline ctl [flags] start                    begin a fresh run (epoch 0, new results)
  shardline ctl [flags] standby                  stop running jobs until the next start

Flags:
`

// Ctl runs the "shardline ctl" command.
func Ctl(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := config.NewFlagSet("ctl", stderr)
	addr := fs.String("coordinator", "COORDINATOR_ADDR", "localhost:7474", "coordinator gRPC address")
	token := fs.String("admin-token", "ADMIN_TOKEN", "", "admin token, if the coordinator requires one")
	fs.Usage = func() { fmt.Fprint(stderr, ctlUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		fs.Usage()
		return fmt.Errorf("missing action")
	}

	conn, err := grpc.NewClient(*addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	cli := pb.NewCoordinatorClient(conn)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if rest[0] == "state" {
		st, err := cli.GetState(ctx, &pb.Empty{})
		if err != nil {
			return err
		}
		mode := "running"
		if st.Standby {
			mode = "standby"
		}
		fmt.Fprintf(stdout, "%s · epoch %d · jobs completed %d · adaptive %v\n", mode, st.PlanEpoch, st.JobsCompleted, st.Adaptive)
		for _, w := range st.Workers {
			fmt.Fprintf(stdout, "  %-10s %-9s speed %5.1f  assigned %5.1f%%  actual %5.1f%%  %7.1f items/s\n",
				w.Name, w.State, w.SpeedScore, 100*w.AssignedRatio, 100*w.ActualRatio, w.ItemsPerS)
		}
		return nil
	}

	if rest[0] == "start" || rest[0] == "standby" {
		action := pb.LifecycleRequest_STANDBY
		if rest[0] == "start" {
			action = pb.LifecycleRequest_START
		}
		if _, err := cli.Lifecycle(ctx, &pb.LifecycleRequest{Action: action, AdminToken: *token}); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: done\n", rest[0])
		return nil
	}

	ctl, name, err := parseAction(rest)
	if err != nil {
		fs.Usage()
		return err
	}
	_, err = cli.Control(ctx, &pb.ControlRequest{WorkerName: name, Control: ctl, AdminToken: *token})
	if err == nil {
		fmt.Fprintf(stdout, "sent %s to %s\n", ctl.Action, name)
	}
	return err
}

func parseAction(args []string) (*pb.WorkerControl, string, error) {
	actions := map[string]pb.WorkerControl_Action{
		"heal":   pb.WorkerControl_HEAL,
		"slow":   pb.WorkerControl_SLOW,
		"fast":   pb.WorkerControl_FAST,
		"freeze": pb.WorkerControl_FREEZE,
		"crash":  pb.WorkerControl_CRASH,
	}
	action, ok := actions[args[0]]
	if !ok {
		return nil, "", fmt.Errorf("unknown action %q", args[0])
	}
	if len(args) < 2 {
		return nil, "", fmt.Errorf("%s needs a worker name", args[0])
	}
	ctl := &pb.WorkerControl{Action: action}
	if action == pb.WorkerControl_SLOW || action == pb.WorkerControl_FAST {
		if len(args) < 3 {
			return nil, "", fmt.Errorf("%s needs a factor, e.g. %s %s 2", args[0], args[0], args[1])
		}
		f, err := strconv.ParseFloat(args[2], 64)
		if err != nil || f < 1 {
			return nil, "", fmt.Errorf("factor must be a number ≥ 1, got %q", args[2])
		}
		ctl.Factor = f
	}
	return ctl, args[1], nil
}
