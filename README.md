# Shardline

**Run an AI model across machines of different speeds, and keep it fast when one slows down, freezes, crashes, or a new machine joins.**

Shardline splits every batch of work (handwritten digits, classified by a trained neural network) across a cluster of workers, in proportion to how fast each one **really** is. It keeps measuring, re-balances when a machine drifts from the plan, and moves unfinished work off machines that fail, without losing or duplicating a single result.

**Live:** [shardline.hslay13.online](https://shardline.hslay13.online), a cluster on a Raspberry Pi 5 (creating an account needs an invite code) · **Run it yourself:** one command, [below](#try-it).

![The Shardline dashboard](docs/screenshots/02-overview.png)

## What makes it different

- **A slowdown is absorbed in the very next job.** When a worker finishes early, it takes over the unstarted tail of a slower worker's range, in the same job (work stealing). The slower worker decides where to cut from its own live pace, so the two finish together. On the Pi, with one worker 3× slower, job latency in the first 10 seconds was **852 ms with stealing against 1,782 ms without**, and it settled at the best possible.
- **It trusts measurements, not labels.** Every worker's share of the work comes from its measured throughput, re-checked every 5 seconds. Relative drift, a two-check hysteresis and a cooldown keep it from oscillating, and a 1 % floor keeps a slowed machine measured, so its recovery is noticed.
- **Any computer can join the running cluster, from anywhere, with one command.** No restart and no configuration: with the join code, the launch script's *Join* option connects through the dashboard's own web address. A laptop joined the Pi's cluster mid-run, measured its own speed, and within seconds received **47 % of the work**, because it was really **1.8× faster** than the Pi's fastest worker, although both declared about the same speed.
- **It tells a crash from a hang, and never loses or double-counts work.** A broken connection is suspected at once, silence after 6 s. Unfinished work is re-sent under a new attempt number, late results from the old attempt are ignored, and every image keeps the first answer it gets. A frozen worker that wakes up recovers on its own connection.
- **Every claim is measured, live, on the dashboard.** One-click scenarios slow, crash or freeze a worker, narrate what happens, and measure it against the best any plan could do.
- **Any machine can check any other.** Predictions are bit-identical on ARM and x86: draw a digit, and every worker (Pi containers and laptop alike) gives the same answer.

## A real laptop joins the Pi

<p>
  <img src="docs/screenshots/13-laptop-workers.png" alt="Five workers, one of them a real laptop with a measured speed" width="100%">
</p>
<p>
  <img src="docs/screenshots/14-laptop-throughput.png" alt="Throughput per worker after the laptop joined, with measured and assigned shares" width="55%">
  <img src="docs/screenshots/15-laptop-draw.png" alt="A drawn 7 classified by all five workers" width="38%">
</p>

The laptop's card says *real machine · measured speed*. Its share settles where its measured throughput puts it (47 %), and a hand-drawn 7 gets the same answer from all five workers.

## Try it

Nothing to install: the script uses Docker if it is running, and otherwise downloads one small executable.

```bash
curl -fsSL https://raw.githubusercontent.com/HSley13/shardline/main/shardline.sh | sh      # macOS / Linux
```
```powershell
irm https://raw.githubusercontent.com/HSley13/shardline/main/shardline.ps1 | iex           # Windows
```

Choose **1** to run a cluster on your machine. The dashboard opens at http://localhost:7473: create an account, then press *Slow ×3*, *Crash* or *Freeze* on any worker and watch the cluster react. Run the command again and choose **4** to stop.

Choose **5** to lend your computer to the live cluster on the Pi instead: with the join code from the owner, it joins as a worker within seconds and appears on the live dashboard. Press Ctrl-C to leave.

## Results on a Raspberry Pi 5

| | |
|---|---|
| One worker 3× slower: median job latency | **1,851 ms** with a fixed plan, **1,017 ms** with re-balancing, **793 ms** with re-balancing and work stealing (−57 %), the best possible being 805 ms |
| The first 10 s of that slowdown | **1,782 ms** while re-balancing catches up, **852 ms** with work stealing |
| Crash | suspected in **0.05 s**, its work moved at once, rejoined after 15 s |
| Hang | suspected after **6.0 s** of silence, dead at 10 s, recovered 0.5 s after healing |
| Jobs | none lost or wrong in any run; model accuracy **98.9 %** |

The raw data is in [`results/final/`](results/final/).

## Learn more

- **[User guide](docs/guide.md):** every button, scenario and command, settings, deploying on a Raspberry Pi, and adding your own computer to a cluster.
- **[How it works](docs/how-it-works.md):** the design in one page.
- **[Test results](docs/test-results.md):** every test case, all passing, run on Linux, macOS and Windows.

---

_Term project for CSIE52400 Distributed Systems, National Dong Hwa University, Fall 2026._
