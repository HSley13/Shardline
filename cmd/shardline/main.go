// Command shardline runs every role of the Shardline cluster from one binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/HSley13/shardline/internal/client"
	"github.com/HSley13/shardline/internal/config"
	"github.com/HSley13/shardline/internal/coordinator"
	"github.com/HSley13/shardline/internal/launcher"
	"github.com/HSley13/shardline/internal/worker"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = `Shardline — adaptive distributed inference scheduler

Usage:
  shardline <command> [flags]

Commands:
  coordinator   run the coordinator and dashboard
  worker        run a worker that dials out to a coordinator
  client        submit jobs and verify results
  local         run a whole cluster on this machine (coordinator, workers, client)
  ctl           fault injection: slow | freeze | crash | heal a worker, or show state
  version       print the version

Run "shardline <command> -h" for the flags of a command.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "shardline:", err)
		}
		os.Exit(2)
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errors.New("missing command")
	}
	cmd, rest := args[0], args[1:]
	log := slog.New(slog.NewTextHandler(stderr, nil)).With("role", cmd)
	switch cmd {
	case "coordinator":
		cfg, err := config.ParseCoordinator(rest, stderr)
		if err != nil {
			return err
		}
		return coordinator.Run(ctx, cfg, log)
	case "worker":
		cfg, err := config.ParseWorker(rest, stderr)
		if err != nil {
			return err
		}
		worker.Version = version
		return worker.Run(ctx, cfg, log)
	case "client":
		cfg, err := config.ParseClient(rest, stderr)
		if err != nil {
			return err
		}
		return client.Run(ctx, cfg, log)
	case "local":
		cfg, err := config.ParseLocal(rest, stderr)
		if err != nil {
			return err
		}
		return launcher.Run(ctx, cfg, log)
	case "ctl":
		return client.Ctl(ctx, rest, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "shardline", version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	default:
		fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", cmd)
	}
}
