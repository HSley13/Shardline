// Package config parses each role's settings from command-line flags, falling
// back to environment variables so Docker Compose and systemd units can
// configure nodes without long command lines. A flag always wins over the
// environment.
package config

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

// FlagSet is a flag.FlagSet whose flags can also be set from the environment.
type FlagSet struct {
	*flag.FlagSet
	env map[string]string // flag name → environment variable
}

func NewFlagSet(name string, output io.Writer) *FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	return &FlagSet{FlagSet: fs, env: map[string]string{}}
}

func (f *FlagSet) bind(name, env, usage string) string {
	f.env[name] = env
	return fmt.Sprintf("%s (env %s)", usage, env)
}

func (f *FlagSet) String(name, env, def, usage string) *string {
	return f.FlagSet.String(name, def, f.bind(name, env, usage))
}

func (f *FlagSet) Int(name, env string, def int, usage string) *int {
	return f.FlagSet.Int(name, def, f.bind(name, env, usage))
}

func (f *FlagSet) Float64(name, env string, def float64, usage string) *float64 {
	return f.FlagSet.Float64(name, def, f.bind(name, env, usage))
}

func (f *FlagSet) Bool(name, env string, def bool, usage string) *bool {
	return f.FlagSet.Bool(name, def, f.bind(name, env, usage))
}

func (f *FlagSet) Duration(name, env string, def time.Duration, usage string) *time.Duration {
	return f.FlagSet.Duration(name, def, f.bind(name, env, usage))
}

// Parse parses args, then fills every flag that was not given on the command
// line from its environment variable, if that variable is set.
func (f *FlagSet) Parse(args []string) error {
	if err := f.FlagSet.Parse(args); err != nil {
		return err
	}
	given := map[string]bool{}
	f.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	for name, env := range f.env {
		if given[name] {
			continue
		}
		if v, ok := os.LookupEnv(env); ok {
			if err := f.Set(name, v); err != nil {
				return fmt.Errorf("environment variable %s: %w", env, err)
			}
		}
	}
	return nil
}
