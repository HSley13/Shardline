// Command shardline runs every role of the Shardline cluster from one binary.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/HSley13/shardline/internal/config"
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
  ctl           fault injection: slow | freeze | crash | heal a worker
  version       print the version

Run "shardline <command> -h" for the flags of a command.
`

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "shardline:", err)
		}
		os.Exit(2)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return errors.New("missing command")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "coordinator":
		cfg, err := config.ParseCoordinator(rest, stderr)
		if err != nil {
			return err
		}
		return notYet(stdout, cmd, cfg)
	case "worker":
		cfg, err := config.ParseWorker(rest, stderr)
		if err != nil {
			return err
		}
		return notYet(stdout, cmd, cfg)
	case "client":
		cfg, err := config.ParseClient(rest, stderr)
		if err != nil {
			return err
		}
		return notYet(stdout, cmd, cfg)
	case "local", "ctl":
		return notYet(stdout, cmd, rest)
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

// notYet stands in for roles that later phases implement (README §18).
func notYet(w io.Writer, cmd string, cfg any) error {
	fmt.Fprintf(w, "%s: parsed config %+v\n", cmd, cfg)
	return fmt.Errorf("%s is not implemented yet", cmd)
}
