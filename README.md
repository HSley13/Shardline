# Shardline

**A self-balancing AI cluster for machines of different speeds. When one slows down in the middle of a task, an idle machine takes over the part it has not reached yet: the job finishes on time, and nothing is computed twice.**

[![CI](https://github.com/HSley13/Shardline/actions/workflows/ci.yml/badge.svg)](https://github.com/HSley13/Shardline/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/HSley13/Shardline)](https://github.com/HSley13/Shardline/releases/latest)
[![Go](https://img.shields.io/github/go-mod/go-version/HSley13/Shardline)](go.mod)

**[Live demo](https://shardline.hslay13.online)** · **[Try it in one command](#get-started-in-one-command)** · **[User guide](docs/guide.md)** · **[How it works](docs/how-it-works.md)**

![The Shardline dashboard](docs/screenshots/02-overview.png)

## The idea: split the task that is already running

Most distributed schedulers balance work **between** tasks. Once a task has started on a machine, it stays there, so a machine that slows down halfway through holds up the whole job. Shardline balances work **inside** a running task:

- **A worker that finishes early is given the tail of the slowest worker's range**, in the same job.
- **The slow worker chooses where to cut**, from how fast it is going right now, so that both finish at the same time. The coordinator's numbers are exactly the ones that are out of date when a machine has just slowed down.
- **Nothing is computed twice**: the cut is always at an item the slow worker has not reached yet, and it keeps computing while it answers.

```mermaid
sequenceDiagram
    participant I as Idle worker
    participant C as Coordinator
    participant S as Slowed worker (images 0–699)
    I->>C: done with my part of the job
    C->>S: give up your tail (the idle worker's speed)
    Note over S: still computing, at image 400:<br/>splits what is left by the two speeds
    S->>C: I stop at image 610
    C->>I: images 610–699
    S->>C: results 0–609
    I->>C: results 610–699
```

How this compares with the usual approaches, when one machine slows down during a task:

| Approach | The task already running on the slow machine | Work done twice |
|---|---|---|
| Fixed split | finishes there; the whole job waits | none |
| Task queues (Celery, Dask, Ray) | finishes there; only later tasks go elsewhere | none |
| Speculative execution (MapReduce, Spark) | a second copy races it on another machine | up to the whole task |
| Range splitting (Cilk, Intel TBB) | its tail is split, but only between threads of one machine | none |
| **Shardline** | **its tail is split across machines, at a cut the slow machine chooses** | **none** |

**Measured on a Raspberry Pi 5**, with one of four workers suddenly 3× slower: in the first 10 seconds, before re-balancing can react, latency was **852 ms with mid-task stealing against 1,782 ms without**, and it settled at **793 ms, the best the remaining capacity allows** (805 ms).

**Where it is useful**: any job made of independent items (batch AI inference, image and video frames, rendering, simulations, record-by-record data processing) on machines that are uneven or shared, such as lab and office PCs, laptops, edge devices, or cloud instances that slow down when their credits run out.

## Why Shardline

- **Real clusters are uneven, and they never stay still.**
  - A laptop throttles, a shared server gets busy, a home device drops off the network.
  - A plan that splits work once is wrong a minute later, and every job then waits for the slowest machine.
- **Shardline never stops measuring, and adapts while the work is running.**
  - It splits every batch in proportion to how fast each machine **really** is, not what it claims.
  - It rebalances when reality drifts, moves work off machines that fail, and welcomes new ones mid-run.
  - It never loses or duplicates a single result along the way.
- **Use the machines you already have, instead of one big server.**
  - Lab PCs, laptops and small devices of any speed become one inference cluster; you add capacity by letting another computer join, with no restart.
  - There is no single machine to buy, and losing a worker costs a share of the speed, not the service.

## Highlights

- **A slowdown is absorbed in the job where it happens**
  - Mid-task work stealing (see [the idea](#the-idea-split-the-task-that-is-already-running)): an idle worker takes over the unstarted tail of a slower worker's range.
  - On a Raspberry Pi 5: **852 ms instead of 1,782 ms** in the first 10 seconds of a 3× slowdown, settling at the best possible latency.
- **Any computer can join the live cluster, from anywhere**
  - One command and a join code, with no restart and no configuration.
  - It connects through the dashboard's own web address, so it works across networks and firewalls.
  - A laptop joined mid-run, measured its own speed, and took **47 % of the work**: it was really **1.8× faster** than the Pi's fastest worker, although both declared about the same speed.
- **It trusts measurements, not labels**
  - Every worker's share comes from its measured throughput, re-checked every 5 seconds.
  - Hysteresis and a cooldown keep it from oscillating.
  - A 1 % floor keeps a slowed machine measured, so its recovery is noticed.
- **It tells a crash from a hang, and never loses work**
  - A broken connection is suspected at once; silence, after 6 seconds.
  - Unfinished work is re-sent under a new attempt number, and late answers from the old attempt are ignored.
  - A frozen machine that wakes up recovers on its own connection.
- **Every claim is measured, live**
  - One-click scenarios slow, crash or freeze a worker, narrate each step, and score the result against the best any plan could do.
  - A live panel shows the numbers before and after every command, and each reaction as it happens.
- **Real AI, verifiable everywhere**
  - A trained neural network recognises handwritten digits with **98.9 % accuracy**.
  - Its predictions are bit-identical on ARM and x86, so any machine can check any other.
  - Draw a digit on the dashboard, and every worker answers it, side by side.

## See it in action: a real laptop joins the Pi

<p>
  <img src="docs/screenshots/13-laptop-workers.png" alt="Five workers, one of them a real laptop with a measured speed" width="100%">
</p>
<p>
  <img src="docs/screenshots/14-laptop-throughput.png" alt="Throughput per worker after the laptop joined, with measured and assigned shares" width="55%">
  <img src="docs/screenshots/15-laptop-draw.png" alt="A drawn 7 classified by all five workers" width="38%">
</p>

- **Top:** five workers. Four are containers on the Pi; the fifth, marked *real machine*, is a laptop that just joined.
- **Left:** its throughput settles near 1,600 images per second, and its assigned share (47 %) lands right on its measured one.
- **Right:** a hand-drawn 7, recognised by all five workers with the same answer.

## Get started in one command

Nothing to install. The script uses Docker if it is running, and otherwise downloads one small, checksum-verified executable.

```bash
curl -fsSL https://raw.githubusercontent.com/HSley13/shardline/main/shardline.sh | sh      # macOS / Linux
```
```powershell
irm https://raw.githubusercontent.com/HSley13/shardline/main/shardline.ps1 | iex           # Windows
```

Then pick from the menu:

- **1) Run locally:** a coordinator and four workers on your machine, with the dashboard at http://localhost:7473.
  - Create an account, then press *Slow ×3*, *Crash* or *Freeze* on any worker and watch the cluster react.
- **5) Join:** lend your computer to the live cluster on the Pi.
  - Enter the join code from the owner; your machine appears on the live dashboard within seconds.
  - Press Ctrl-C to leave.
- **4) Stop:** stop everything the script started.

## Results on a Raspberry Pi 5

| Scenario | Measured |
|---|---|
| One worker 3× slower | median job latency **1,851 ms** with a fixed plan, **1,017 ms** with rebalancing, **793 ms** with rebalancing and work stealing (**−57 %**); best possible 805 ms |
| The first 10 s of that slowdown | **1,782 ms** while rebalancing catches up, **852 ms** with work stealing |
| A worker crashes | suspected in **0.05 s**, its work moved at once, back after 15 s |
| A worker hangs | suspected after **6.0 s** of silence, declared dead at 10 s, recovered 0.5 s after healing |
| Every run | **no job lost or wrong**; model accuracy **98.9 %** |

- The raw data is in [`results/final/`](results/final/).

## Under the hood

- **One Go executable** for every role: coordinator, worker, client, a whole local cluster, and a control tool.
- **gRPC** between nodes; workers dial out over a single stream, so they can sit behind routers and NAT.
- **A live, bilingual dashboard** (English and 繁體中文) with accounts, explicit consent, and hashed passwords.
- **A permanent deployment** on a Raspberry Pi 5 in Docker, published through a Cloudflare tunnel.
- **97 test cases** with the race detector, run on Linux, macOS and Windows for every change.

## Learn more

- **[User guide](docs/guide.md):** every button, scenario and command, the settings, deploying on a Raspberry Pi, and adding your own computer.
- **[How it works](docs/how-it-works.md):** the design on one page, from proportional sharding to work stealing.
- **[Test results](docs/test-results.md):** every test case, and what it covers.

---

_Term project for CSIE52400 Distributed Systems, National Dong Hwa University, Fall 2026._
