package config

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

type Coordinator struct {
	ListenAddr    string
	DashboardAddr string
	JoinToken     string
	AdminToken    string
	Heartbeat     time.Duration
	SuspectAfter  int // missed heartbeats before SUSPECTED
	DeadAfter     int // missed heartbeats before DEAD
	Adaptive      bool
	// WorkStealing lets a worker that finishes its range early take over the
	// unstarted tail of a slower worker's range in the same job.
	WorkStealing   bool
	DriftThreshold float64
	CheckInterval  time.Duration
	Hysteresis     int
	Window         int
	Cooldown       time.Duration
	MinShare       float64
	ResultsDir     string
	// Standby starts the coordinator waiting for a Start (dashboard or ctl):
	// workers connect, but no jobs run until then.
	Standby bool
	// IdleStandby returns a running cluster to standby once nobody has viewed
	// the dashboard for this long (0 = never).
	IdleStandby time.Duration
	// UsersFile stores the dashboard's accounts; InviteCode, when set, is
	// required to register one.
	UsersFile  string
	InviteCode string
}

type Worker struct {
	CoordinatorAddr string
	Name            string
	Speed           float64 // 0 means "auto": measure with a benchmark
	Threads         int
	JoinToken       string
	// CrashRestartDelay: after a CRASH action, the next start of this worker
	// waits until this long after the crash before connecting. It lets a
	// supervisor that restarts instantly (Docker) still show the worker DEAD
	// and then rejoining. 0 disables it.
	CrashRestartDelay time.Duration
	// Host is the host name shown on the dashboard (default: os.Hostname).
	Host string
}

type Client struct {
	CoordinatorAddr string
	Jobs            int // 0 = forever
	Items           int
	PayloadBytes    int
	Interval        time.Duration
	Verify          string // none | sample | all
	ResultsDir      string
}

func ParseCoordinator(args []string, out io.Writer) (Coordinator, error) {
	var c Coordinator
	fs := NewFlagSet("coordinator", out)
	listen := fs.String("listen", "LISTEN_ADDR", "0.0.0.0:7474", "gRPC bind address")
	dash := fs.String("dashboard", "DASHBOARD_ADDR", ":7473", "dashboard bind address")
	join := fs.String("token", "JOIN_TOKEN", "", "token workers must present (empty = open)")
	admin := fs.String("admin-token", "ADMIN_TOKEN", "", "token for fault injection (empty = open)")
	hbMS := fs.Int("heartbeat-ms", "HEARTBEAT_INTERVAL_MS", 2000, "heartbeat period in milliseconds")
	suspect := fs.Int("suspect-after", "SUSPECT_AFTER", 3, "missed heartbeats before SUSPECTED")
	dead := fs.Int("dead-after", "DEAD_AFTER", 5, "missed heartbeats before DEAD")
	adaptive := fs.Bool("adaptive", "ADAPTIVE", true, "re-shard on throughput drift (false = static baseline)")
	stealing := fs.Bool("work-stealing", "WORK_STEALING", true, "let idle workers take over the tail of slower workers' ranges within a job")
	drift := fs.Float64("drift-threshold", "DRIFT_THRESHOLD", 0.20, "relative drift that triggers a re-shard")
	checkS := fs.Float64("check-interval", "CHECK_INTERVAL_S", 5, "seconds between drift checks")
	hyst := fs.Int("hysteresis", "HYSTERESIS_CHECKS", 2, "consecutive drifting checks required")
	window := fs.Int("window", "SLIDING_WINDOW_SIZE", 10, "samples per throughput window")
	coolS := fs.Float64("cooldown", "RESHARD_COOLDOWN_S", 10, "minimum seconds between drift re-shards")
	minShare := fs.Float64("min-share", "MIN_SHARE", 0.01, "starvation floor per live worker")
	results := fs.String("results", "RESULTS_DIR", defaultResultsDir(), "directory for CSV metrics")
	standby := fs.Bool("standby", "START_STANDBY", false, "start in standby: no jobs run until Start is pressed")
	idle := fs.Duration("idle-standby", "IDLE_STANDBY", 0, "go back to standby after this long without dashboard viewers (0 = never)")
	users := fs.String("users", "USERS_FILE", "data/users.json", "file that stores the dashboard's user accounts")
	invite := fs.String("invite-code", "INVITE_CODE", "", "code required to create a dashboard account (empty = open registration)")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c = Coordinator{
		Standby:        *standby,
		IdleStandby:    *idle,
		UsersFile:      *users,
		InviteCode:     *invite,
		ListenAddr:     *listen,
		DashboardAddr:  *dash,
		JoinToken:      *join,
		AdminToken:     *admin,
		Heartbeat:      time.Duration(*hbMS) * time.Millisecond,
		SuspectAfter:   *suspect,
		DeadAfter:      *dead,
		Adaptive:       *adaptive,
		WorkStealing:   *stealing,
		DriftThreshold: *drift,
		CheckInterval:  seconds(*checkS),
		Hysteresis:     *hyst,
		Window:         *window,
		Cooldown:       seconds(*coolS),
		MinShare:       *minShare,
		ResultsDir:     *results,
	}
	return c, c.validate()
}

func (c Coordinator) validate() error {
	switch {
	case c.Heartbeat <= 0:
		return fmt.Errorf("heartbeat must be positive")
	case c.SuspectAfter < 1 || c.DeadAfter <= c.SuspectAfter:
		return fmt.Errorf("need 1 <= suspect-after < dead-after, got %d and %d", c.SuspectAfter, c.DeadAfter)
	case c.DriftThreshold <= 0:
		return fmt.Errorf("drift-threshold must be positive")
	case c.CheckInterval <= 0:
		return fmt.Errorf("check-interval must be positive")
	case c.Hysteresis < 1:
		return fmt.Errorf("hysteresis must be at least 1")
	case c.Window < 1:
		return fmt.Errorf("window must be at least 1")
	case c.Cooldown < 0:
		return fmt.Errorf("cooldown must not be negative")
	case c.MinShare < 0 || c.MinShare >= 1:
		return fmt.Errorf("min-share must be in [0, 1)")
	}
	return nil
}

func ParseWorker(args []string, out io.Writer) (Worker, error) {
	var w Worker
	fs := NewFlagSet("worker", out)
	coord := fs.String("coordinator", "COORDINATOR_ADDR", "localhost:7474", "coordinator gRPC address, or its dashboard's https:// address to join over the web")
	name := fs.String("name", "WORKER_NAME", hostname(), "stable worker name (used to recognize a rejoin)")
	speed := fs.String("speed", "SPEED_SCORE", "50", "emulated speed score (higher = faster), or \"auto\" to measure")
	threads := fs.Int("threads", "WORKER_THREADS", 1, "compute goroutines")
	join := fs.String("token", "JOIN_TOKEN", "", "join token expected by the coordinator")
	host := fs.String("host", "WORKER_HOST", "", "host name shown on the dashboard (default: this machine's hostname)")
	crashDelay := fs.Duration("crash-restart-delay", "CRASH_RESTART_DELAY", 0, "after a CRASH action, wait this long before rejoining on the next start (0 = off)")
	if err := fs.Parse(args); err != nil {
		return w, err
	}
	w = Worker{CoordinatorAddr: *coord, Name: *name, Threads: *threads, JoinToken: *join, CrashRestartDelay: *crashDelay, Host: *host}
	if *speed != "auto" {
		s, err := strconv.ParseFloat(*speed, 64)
		if err != nil || s <= 0 || s > 100 {
			return w, fmt.Errorf("speed must be in (0, 100] or \"auto\", got %q", *speed)
		}
		w.Speed = s
	}
	if w.Threads < 1 {
		return w, fmt.Errorf("threads must be at least 1")
	}
	return w, nil
}

func ParseClient(args []string, out io.Writer) (Client, error) {
	var c Client
	fs := NewFlagSet("client", out)
	coord := fs.String("coordinator", "COORDINATOR_ADDR", "localhost:7474", "coordinator gRPC address")
	jobs := fs.Int("jobs", "JOBS", 0, "jobs to submit (0 = forever)")
	items := fs.Int("items", "ITEMS", 1000, "items per job")
	payload := fs.Int("payload-bytes", "PAYLOAD_BYTES", 0, "extra payload bytes per chunk (makes network cost visible)")
	interval := fs.Duration("interval", "JOB_INTERVAL", 0, "pause between jobs")
	verify := fs.String("verify", "VERIFY", "sample", "result verification: none, sample (5%) or all")
	results := fs.String("results", "RESULTS_DIR", defaultResultsDir(), "directory for CSV metrics")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	c = Client{
		CoordinatorAddr: *coord,
		Jobs:            *jobs,
		Items:           *items,
		PayloadBytes:    *payload,
		Interval:        *interval,
		Verify:          *verify,
		ResultsDir:      *results,
	}
	switch {
	case c.Jobs < 0:
		return c, fmt.Errorf("jobs must not be negative")
	case c.Items < 1:
		return c, fmt.Errorf("items must be at least 1")
	case c.Verify != "none" && c.Verify != "sample" && c.Verify != "all":
		return c, fmt.Errorf("verify must be none, sample or all, got %q", c.Verify)
	}
	return c, nil
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "worker"
	}
	return h
}

func defaultResultsDir() string {
	return "results/" + time.Now().Format("20060102-150405")
}

// Local configures "shardline local": a whole cluster as child processes.
type Local struct {
	Workers       []WorkerSpec
	Jobs          int
	Items         int
	ListenAddr    string
	DashboardAddr string
	RestartAfter  time.Duration // restart a crashed worker after this long (0 = never)
	ResultsDir    string
	Adaptive      bool
}

type WorkerSpec struct {
	Name  string
	Speed string
}

func ParseLocal(args []string, out io.Writer) (Local, error) {
	var l Local
	fs := NewFlagSet("local", out)
	workers := fs.String("workers", "LOCAL_WORKERS", "fast:100,medium:60,slow:25,tiny:10", "comma-separated name:speed list")
	jobs := fs.Int("jobs", "JOBS", 0, "jobs for the client to submit (0 = forever)")
	items := fs.Int("items", "ITEMS", 1000, "items per job")
	listen := fs.String("listen", "LISTEN_ADDR", "127.0.0.1:7474", "coordinator gRPC address")
	dash := fs.String("dashboard", "DASHBOARD_ADDR", "127.0.0.1:7473", "dashboard address")
	restart := fs.Duration("restart-after", "RESTART_AFTER", 15*time.Second, "restart a crashed worker after this long (0 = never)")
	results := fs.String("results", "RESULTS_DIR", defaultResultsDir(), "directory for CSV metrics")
	adaptive := fs.Bool("adaptive", "ADAPTIVE", true, "re-shard on throughput drift (false = static baseline)")
	if err := fs.Parse(args); err != nil {
		return l, err
	}
	l = Local{
		Jobs:          *jobs,
		Items:         *items,
		ListenAddr:    *listen,
		DashboardAddr: *dash,
		RestartAfter:  *restart,
		ResultsDir:    *results,
		Adaptive:      *adaptive,
	}
	seen := map[string]bool{}
	for _, part := range strings.Split(*workers, ",") {
		name, speed, ok := strings.Cut(strings.TrimSpace(part), ":")
		if !ok || name == "" || speed == "" {
			return l, fmt.Errorf("worker %q: want name:speed", part)
		}
		if seen[name] {
			return l, fmt.Errorf("duplicate worker name %q", name)
		}
		seen[name] = true
		if speed != "auto" {
			if s, err := strconv.ParseFloat(speed, 64); err != nil || s <= 0 || s > 100 {
				return l, fmt.Errorf("worker %q: speed must be in (0, 100] or auto", name)
			}
		}
		l.Workers = append(l.Workers, WorkerSpec{Name: name, Speed: speed})
	}
	if l.Jobs < 0 || l.Items < 1 {
		return l, fmt.Errorf("jobs must be ≥ 0 and items ≥ 1")
	}
	return l, nil
}
