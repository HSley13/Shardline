# Shardline

**An adaptive, fault-tolerant scheduler for running AI inference across machines of different speeds.**

Shardline runs a trained neural network that recognises handwritten digits on a cluster of machines. It splits each batch of images across the workers in proportion to how fast each one is, then **keeps watching** their real throughput. When a machine slows down (thermal throttling, another program, a congested link), it re-balances the work. When a machine crashes or hangs, its unfinished work moves to the others and nothing is lost. When the machine comes back, it gets work again.

Everything runs from one small executable, with a live web dashboard where you can slow down, freeze or crash any worker and watch the cluster react. The dashboard has user accounts: you register (with consent to a short, explicit privacy notice) and sign in with a username and password.

**Live demo:** [shardline.hslay13.online](https://shardline.hslay13.online), a cluster running on a Raspberry Pi 5. Creating an account there needs an invite code from the owner.

_Term project for CSIE52400 Distributed Systems, National Dong Hwa University, Fall 2026._

---

## Quick start

Nothing needs to be installed. If Docker is running, every node runs in its own container. Otherwise the script downloads one self-contained `shardline` executable for your system and runs the nodes as separate processes.

**macOS / Linux**

```bash
curl -fsSL https://raw.githubusercontent.com/HSley13/shardline/main/shardline.sh | sh
```

**Windows (PowerShell)**

```powershell
irm https://raw.githubusercontent.com/HSley13/shardline/main/shardline.ps1 | iex
```

From a clone of this repository, run `./shardline.sh` or `.\shardline.ps1` instead. Either way you get a menu:

```
  1) Run locally   — start a cluster on this machine and open the dashboard
  2) Demo          — like 1, then play the scenario: slowdown → crash → rejoin → hang → recovery
  3) Live cluster  — open the dashboard of the cluster running on a Raspberry Pi 5
  4) Stop          — stop everything this script started
```

The dashboard opens at **http://localhost:7473**. To skip the menu, pass the choice directly: `./shardline.sh demo`, `./shardline.sh stop`.

---

## What you will see

A local cluster has one coordinator, four workers with speeds **100, 60, 25 and 10**, and a client that submits jobs continuously; each job asks the cluster to classify 1000 handwritten-digit images. The dashboard first asks you to **sign in or create an account**; locally, anyone can register. It then shows:

- **Workers:** state (alive / suspected / dead), measured throughput, and each worker's measured share of the work next to the share it was assigned.
- **Throughput over time** per worker, and **job latency** over time. A grey line marks each re-balance and a dashed blue line each command. Hover to read the values, which keep updating while the pointer rests; click to pin the tooltip.
- **Events:** commands, joins, re-balances, reassigned work, suspicions, deaths and recoveries, with timestamps.
- **A live panel** after every command or scenario: the numbers just before compared with now, every reaction in order with its time since the command, and what the cluster is waiting for next (for example, "suspected after 6.5 s; declared dead at 10 s — in 3 s").
- **The AI at work:** the images of the last job, each framed in the colour of the worker that classified it, with the model's answer (mistakes in red); and a pad where you **draw a digit**. Your drawing is sent to every worker, each classifies it with its own copy of the model, and the page shows every answer, how long each machine took, and the model's confidence.
- **Fault buttons** on every worker:

| Button      | What it simulates                           | What happens next                                                                                                                                       |
| ----------- | ------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **Slow ×3** | the machine becomes 3× slower               | after ~10 s of sustained drift, its share shrinks and job latency recovers                                                                              |
| **Fast ×2** | the machine becomes 2× faster (up to its real speed; off for the full-speed worker) | its share grows after ~10 s, and the others get less |
| **Freeze**  | the process hangs (connection open, silent) | no heartbeats → _suspected_ after 6 s, _dead_ after 10 s; its work is reassigned                                                                        |
| **Crash**   | the process dies                            | connection lost → _suspected_ at once, work reassigned, _dead_ after 10 s; it restarts and rejoins 15 s later (in Docker: `docker start` its container) |
| **Heal**    | the machine returns to normal               | a frozen worker comes back; a slowed or sped-up one returns to its declared speed and share                                                             |

Every job's result is checked against an independent recomputation. You should never see a wrong or lost result, whatever you click.

### Showcase

The **Showcase** panel runs scripted scenarios on the live cluster with one click. Each one narrates every step on screen, then shows the numbers it measured:

| Scenario | What it shows | Measured |
|----------|---------------|----------|
| **Guided tour** (~2.5 min) | slowdown, crash, rejoin and hang, one after another | everything below |
| **Slowdown and adaptation** (~2 min) | a worker becomes 3× slower and later recovers | time to re-balance, shares before and after, job latency in each phase |
| **Crash and recovery** (~45 s) | a worker process dies in the middle of a job | detection time, reassigned ranges, time to dead, time to rejoin, failed jobs |
| **Hang detection** (~40 s) | a worker freezes with its connection still open | detection by missed heartbeats, time to dead, recovery after heal |
| **Static vs adaptive** (~3 min) | the same 3× slowdown with a fixed plan, then an adaptive one | job latency for each, the improvement, and the best possible latency |

In local test runs, static vs adaptive showed about 40 % lower job latency with re-balancing (680 ms vs 418 ms, with 371 ms the best possible). The panel also switches between adaptive and static mode, resets the cluster to a clean state, and offers `events.csv`, `throughput.csv` and `config.json` for download.

The page is available in **English and Traditional Chinese (繁體中文)**: use the button at the top right. It starts in the browser's language.

---

## A tour in pictures

All screenshots come from a real local cluster: four workers with speeds 100, 60, 25 and 10, classifying handwritten digits.

**Sign in or create an account.** The dashboard opens on this screen. Registering shows exactly what is stored and why, and needs an explicit consent tick (and, on the live cluster, an invite code).

![Create-account screen with the privacy notice and consent box](docs/screenshots/00-signin.png)

**Standby.** A deployed cluster waits until a visitor starts a fresh run: plan epoch 0, empty charts, a new results folder.

![Standby screen with the "Start a fresh run" button](docs/screenshots/01-standby.png)

**A running cluster.** Summary tiles on the left, three per row, with the live charts on the right; the tiles include the model's accuracy on the images it has just classified, the showcase panel and one card per worker. On each card, the bar is the worker's measured share of the throughput and the tick is the share it was assigned. When they line up, the plan matches reality.

![Dashboard of a running cluster](docs/screenshots/02-overview.png)

**A scenario in progress.** One worker was made 3× slower. After two drift checks, the coordinator re-balanced it, and the banner narrates each step.

![The "Slowdown and adaptation" scenario running](docs/screenshots/03-scenario-running.png)

**Controls on the left, charts on the right.** On a wide screen the live charts stay beside the worker cards, so the effect of every button is visible without scrolling. Here the medium worker has just been slowed 3×: its throughput drops, job latency jumps from about 350 ms to about 860 ms, and falls back to about 420 ms once the work is re-balanced (vertical line).

![Throughput and latency charts during a slowdown](docs/screenshots/05-charts.png)

**After every command.** Clicking *Slow ×3* on medium opens a live panel: the numbers just before compared with now, what the cluster is waiting for, and each reaction with its time since the click. Here the re-balance came 10.8 s later.

![Live panel after a Slow ×3 command](docs/screenshots/11-live-panel.png)

![Results of the slowdown scenario](docs/screenshots/04-results-adaptation.png)

**A crash.** The crashed worker is *suspected* the moment its connection breaks. Its unfinished range is reassigned to the others, and its share is spread over them, so no job fails.

![A worker suspected after a crash](docs/screenshots/06-worker-crash.png)

![Event log of the crash](docs/screenshots/07-events.png)

**Static vs adaptive.** The same 3× slowdown, first with a fixed plan, then with re-balancing. The measured latencies are shown next to the best any plan could do.

![Static vs adaptive results](docs/screenshots/08-results-compare.png)

**The AI at work.** The last job's images, each framed in its worker's colour, with every mistake of the job in red; and a hand-drawn 7, classified by all four workers, which agree, with each machine's compute and round-trip time and the model's confidence.

![The AI at work: classified images and a drawn digit](docs/screenshots/12-ai.png)

**繁體中文 and phones.** The whole page is translated, and it works on a phone, in light or dark mode.

<p>
  <img src="docs/screenshots/09-chinese.png" alt="Dashboard in Traditional Chinese" width="68%">
  <img src="docs/screenshots/10-phone-dark.png" alt="Dashboard on a phone in dark mode" width="28%">
</p>

---

## How it works

```
        client ──SubmitJob──► coordinator ◄──── dashboard (browser)
                               ▲   ▲   ▲
                 one stream    │   │   │   opened by each worker
                  per worker   │   │   │
                           worker worker worker …
```

- **Workers dial out.** Each worker opens one gRPC stream to the coordinator. Work goes down it; heartbeats and results come back up. Only the coordinator needs to be reachable, so workers can sit behind home routers or NAT.
- **Proportional sharding.** A job of _N_ items is split into one contiguous range per worker, sized by its share. Every worker always gets at least 1 % of the items, so its speed keeps being measured.
- **The feedback loop.** The coordinator keeps a sliding window of each worker's measured items per second. Every 5 s it compares each worker's share of the measured throughput with the share it was assigned. If the relative difference exceeds 20 % on two consecutive checks, and no re-balance happened in the last 10 s, the coordinator re-balances to the measured shares. The new split applies from the next job.
- **Failure detection.** A broken connection makes a worker _suspected_ at once. Silence does too, after 3 missed heartbeats (6 s). After 10 s it is _dead_. Leaving cleanly removes it immediately.
- **No lost or duplicated work.** A suspected worker's unfinished ranges are split over the others under a new attempt number. Late results from the old attempt are ignored, and each item keeps the first result it receives.
- **The AI workload** is a trained neural network (64 → 1024 → 512 → 10, ReLU) that recognises handwritten digits. It was trained on scikit-learn's bundled digits dataset by `tools/train_digits.py`, and reaches **98.9 % accuracy** on 450 held-out test images. Those images, and the weights, are embedded in the executable, so every node can run and check every job. It is real CPU work, so a busy machine really does slow down, and predictions are bit-identical on ARM and x86, so any node can verify any other. Slower speeds are emulated by repeating the work.
- **Accounts and privacy.** The dashboard's data and actions need a signed-in user. Registering asks for a username, a password and explicit consent. Only the username and a salted PBKDF2-SHA256 hash of the password are stored, in a file only the server can read; passwords and sessions are never written down. Sessions are HTTPS-only, HttpOnly, same-site cookies, and repeated wrong passwords are slowed down. Usernames never appear in logs or downloads, and any user can delete their account.

Run with `--adaptive=false` to get a static scheduler on the same code, for comparison.

---

## Commands

### Launch scripts (no installation needed)

`shardline.sh` (macOS, Linux) and `shardline.ps1` (Windows) take the menu choice as an argument:

| Command | What it does |
|---------|--------------|
| `./shardline.sh` | show the menu |
| `./shardline.sh local` | start a cluster on this machine (coordinator, 4 workers, client) and open the dashboard |
| `./shardline.sh demo` | like `local`, then play a narrated scenario in the terminal: slowdown → crash → rejoin → hang → recovery |
| `./shardline.sh stop` | stop everything the script started |
| `./shardline.sh live` | open the live dashboard on the Raspberry Pi |
| `… --docker` / `--binary` | force containers, or the downloaded executable, instead of choosing automatically |
| `… --offline` | use the executables in `dist/` (or the image tarball) instead of downloading |

### The `shardline` executable

Every role is a subcommand of one executable (`bin/shardline` after `make`):

| Command | What it does |
|---------|--------------|
| `shardline local` | a whole cluster on this machine, as separate processes; dashboard at http://localhost:7473 |
| `shardline coordinator` | run the coordinator and the dashboard (`--listen :7474 --dashboard :7473`) |
| `shardline worker --coordinator <host>:7474 --name <name> --speed <1-100 or auto>` | run a worker; `auto` measures the machine's real speed |
| `shardline client --coordinator <host>:7474 --jobs 0` | submit jobs continuously (or `--jobs N`) and verify every result |
| `shardline ctl state` | print the cluster: mode, epoch, jobs, and each worker's state, share and throughput |
| `shardline ctl slow <worker> 3` | make a worker 3× slower |
| `shardline ctl fast <worker> 2` | make a worker 2× faster, up to the machine's real speed |
| `shardline ctl freeze <worker>` | make a worker hang: connection open, no heartbeats |
| `shardline ctl crash <worker>` | make a worker process exit |
| `shardline ctl heal <worker>` | back to its declared speed, and unfreeze |
| `shardline ctl start` / `standby` | begin a fresh run (epoch 0, new results) / pause jobs until the next start |
| `shardline version` | print the version |

`ctl` talks to `localhost:7474` by default (`--coordinator` to change). When the coordinator has an admin token, pass it with `--admin-token` or `ADMIN_TOKEN`; this is for the owner's terminal, while dashboard users sign in with their account. Run `shardline <command> -h` to list every flag.

**Several machines.** Run `coordinator` on one machine and `worker` on the others, pointing at it. Only the coordinator's ports (7474, 7473) need to be reachable; workers open no ports.

### Building (`make`)

| Command | What it does |
|---------|--------------|
| `make` | build `bin/shardline` |
| `make test` | run every test with the race detector |
| `make run` | build and start a local cluster |
| `make dist` | cross-compile for macOS, Linux and Windows (amd64 and arm64) into `dist/`, with checksums |
| `make proto` | regenerate the gRPC code after editing `proto/shardline.proto` (needs `protoc`) |
| `make docker` / `make image-tar` | build the Docker image / save offline image tarballs |

### Deploying (`deploy/deploy.sh`)

`deploy/deploy.sh <user@host> <command>`, run from your machine:

| Command | What it does |
|---------|--------------|
| `up` | build for the host's CPU, copy, and start (or update) the cluster |
| `status` | show the containers and the cluster state |
| `open` | forward the host's dashboard to http://localhost:7473 on this machine over SSH |
| `invite` | print the invite code needed to create a dashboard account |
| `token` | print the admin token for `shardline ctl` |
| `start` / `standby` | begin a fresh run now / pause until someone presses Start |
| `tunnel` | store a Cloudflare tunnel token and run `cloudflared` with the cluster |
| `join` | run a worker on **this** machine that joins the host's cluster, with its real speed measured (Ctrl-C to leave) |
| `logs` | follow the logs |
| `restart` / `down` | restart every container / stop the cluster (results are kept) |

### Docker Compose

| Command | What it does |
|---------|--------------|
| `docker compose up -d` / `down` | start / stop the coordinator, 4 workers and a client in containers |
| `docker exec shardline-worker-medium-1 stress-ng --cpu 4 -t 60` | slow a worker with real CPU contention |
| `docker kill shardline-worker-slow-1` / `docker start …` | crash a worker / bring it back |
| `docker pause shardline-worker-tiny-1` / `unpause` | hang a worker / resume it |

### Settings

Each flag can also be set through an environment variable; the main ones:

| Variable | Default | Meaning |
|----------|---------|---------|
| `COORDINATOR_ADDR` | `localhost:7474` | where workers and clients connect |
| `SPEED_SCORE` | `50` | a worker's emulated speed (1–100), or `auto` |
| `WORKER_HOST` | the machine's hostname | host name a worker shows on the dashboard |
| `ADAPTIVE` | `true` | `false` turns re-balancing off |
| `DRIFT_THRESHOLD` | `0.20` | relative drift that counts as drifting |
| `CHECK_INTERVAL_S` / `HYSTERESIS_CHECKS` / `RESHARD_COOLDOWN_S` | `5` / `2` / `10` | how often to check, how many drifting checks in a row, minimum time between re-balances |
| `HEARTBEAT_INTERVAL_MS` / `SUSPECT_AFTER` / `DEAD_AFTER` | `2000` / `3` / `5` | failure detection |
| `JOIN_TOKEN` / `ADMIN_TOKEN` | empty (open) | required to join as a worker / for `ctl` actions |
| `USERS_FILE` / `INVITE_CODE` | `data/users.json` / empty (open) | where dashboard accounts are stored / code required to register |
| `START_STANDBY` / `IDLE_STANDBY` | `false` / `0` (off) | start waiting for a Start; return to standby after this long without dashboard viewers |
| `CRASH_RESTART_DELAY` | `0` (off) | after a crash, how long a worker waits before rejoining when it is restarted at once (Docker) |
| `RESULTS_DIR` | `results/<timestamp>` | where the CSV metrics go |

The launch scripts also read `SHARDLINE_PORT` (dashboard port, default 7473) and `SHARDLINE_GRPC_PORT` (default 7474).

---

## Metrics

Every run writes CSV files to its results directory: `shardline-results/` next to where you ran the script, or `results/` for the commands above.

| File             | Contents                                                                                         |
| ---------------- | ------------------------------------------------------------------------------------------------ |
| `events.csv`     | every join, re-balance (old → new shares and drift), reassignment, suspicion, death and recovery |
| `throughput.csv` | per worker, at every drift check: state, measured items/s, assigned share, measured share, drift |
| `jobs.csv`       | per job: latency, plan epoch, whether the result verified, how many ranges were reassigned       |
| `config.json`    | the settings the coordinator ran with                                                            |

---

## Docker

`docker compose up -d` runs every node in its own container (see [Docker Compose](#docker-compose) above). The image is published for amd64 and arm64 as `ghcr.io/hsley13/shardline`.

---

## A permanent cluster on a server or Raspberry Pi

`deploy/deploy.sh` runs the Docker cluster on any 64-bit Linux host you can SSH into, and keeps it running: containers restart on failure and after a reboot. The host needs Docker (with the compose plugin) usable without `sudo`. Your machine needs Go, because the script compiles the binary for the host's CPU and copies it over, so the host never needs a Go toolchain.

```bash
deploy/deploy.sh pi@raspberrypi.local up       # first deploy, and every update
deploy/deploy.sh pi@raspberrypi.local open     # view it at http://localhost:7473
```

The other `deploy.sh` commands are listed under [Commands](#deploying-deploydeploysh).

**Standby and fresh runs.** A deployed cluster boots into **standby**: the dashboard is up and the workers are connected, but no jobs run. A signed-in visitor presses **Start a fresh run**. The plan epoch begins at 0, the workers join one by one, and charts, metrics and CSV files start empty, in a new results folder. **Restart fresh** and **Standby** are on the dashboard too. After 15 minutes with nobody viewing the dashboard (`IDLE_STANDBY`), the cluster returns to standby by itself, so the next visitor again finds it fresh. Outside the dashboard, `shardline ctl start` and `shardline ctl standby` do the same.

**Ports and access.** Both ports bind to `127.0.0.1` on the host, so nothing is exposed directly. To share the dashboard, use a Cloudflare tunnel. If `cloudflared` already runs on the host, point a public hostname at `http://localhost:7473`. Otherwise, `deploy.sh <host> tunnel` asks for a tunnel token and runs `cloudflared` alongside the cluster; in that case set the hostname's service to `http://coordinator:7473`. Visitors must sign in. Creating an account needs the invite code (`deploy.sh <host> invite`), which `deploy.sh up` generates on the first deploy; accounts are kept in `~/shardline/data` on the host.

**What a visitor can reach.** Only the dashboard. A tunnel publishes that one port, never SSH. Without signing in, the dashboard offers only the sign-in page and a health check. Signed in, it offers only the named actions above, and it runs no commands on the host. To limit who can even open the page, put the hostname behind [Cloudflare Access](https://developers.cloudflare.com/cloudflare-one/policies/access/) with an email allow-list.

**Adding a real machine.** `deploy/deploy.sh <host> join` runs a worker on your own computer that joins the cluster on the host, next to its four containers. It reaches the coordinator through an SSH tunnel, so no port is opened and only someone who can log in to the host can add a machine. Instead of an emulated speed, the worker measures its own (`--speed auto`), and the dashboard marks it *real machine*. On a Raspberry Pi 5, a laptop with an Apple M1 measured about 1,700 images per second against about 850 for the Pi's fastest container, and the scheduler gave it about 47 % of the work. *Crash* on its card restarts it after 15 s, like the containers; Ctrl-C makes it leave cleanly. `WORKER_NAME` (default `laptop`) and `WORKER_THREADS` (default 1) change its name and how many cores it uses.

**Load on the host.** The client pauses 500 ms between jobs (`JOB_INTERVAL` in the host's `~/shardline/.env`). Where Docker supports CPU quotas, each container is also capped (`WORKER_CPUS`, default 0.5 of a core). Extra SSH options go in `SSH_OPTS`, for example `SSH_OPTS="-p 2222" deploy/deploy.sh …`.

---

## Building from source

Requires Go (the version listed in `go.mod`); the `make` targets are listed under [Commands](#building-make). The generated gRPC code is committed, so building does not need `protoc`.

```
cmd/shardline/        the executable and its subcommands
internal/coordinator/ registry, failure handling, adaptive plan, dispatch
internal/worker/      worker: stream, reconnect, heartbeats, fault actions
internal/client/      job submitter, result verifier, ctl
internal/monitor/     drift detection and re-balance decisions
internal/detector/    alive / suspected / dead state machine
internal/scheduler/   proportional split of a job into ranges
internal/kernel/      the embedded digit-recognition model (inference workload)
internal/auth/        user accounts: registration, sign-in, sessions
tools/                train_digits.py: trains and exports the model
internal/dashboard/   web dashboard (embedded page, live updates, actions, downloads)
internal/showcase/    the one-click scenarios and their measurements
internal/eventlog/    events.csv, throughput.csv and the dashboard's history
internal/launcher/    `shardline local`
proto/                gRPC protocol
```
