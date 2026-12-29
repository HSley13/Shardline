# How Shardline works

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

## Joining a running cluster

A worker can join at any time, with no restart and no configuration on the coordinator. It dials out, says hello with its name and speed, and the coordinator re-plans at once, estimating the newcomer's throughput from its declared speed until real measurements arrive; the drift loop then corrects the estimate. A worker started with `--speed auto` measures its own speed with a two-second benchmark, and the dashboard marks it *real machine*. Because the scheduler ranks and splits by measured throughput, a real laptop and the emulated Pi workers are compared in the same unit (images per second), whatever their declared scores. A machine can join from anywhere, with the join code: the launch script's *Join* option (or `shardline worker --coordinator https://<dashboard>`) carries the worker's usual gRPC stream inside a WebSocket to the dashboard's `/join` address. A Cloudflare tunnel forwards WebSockets but not raw gRPC, so this is what lets a computer on another network join a cluster whose coordinator is reachable only through its web address. The coordinator hands these connections to the same gRPC server as TCP ones, and checks the join code in the worker's Hello, as for every worker. `deploy/deploy.sh <host> join` does the same over an SSH tunnel for whoever can log in to the host (see the [user guide](guide.md#a-permanent-cluster-on-a-server-or-raspberry-pi)).

A new plan, whether from a join, a failure or drift, applies from the next job. Inside a job, work stealing (below) moves work between running workers.

## Work stealing inside a job

Re-balancing fixes the plan for the *next* job; meanwhile, the current job would still wait for a worker that has just slowed down. With work stealing, a worker that finishes its range early takes over the unstarted tail of a slower worker's range, in the same job:

1. When a worker delivers its last range of a job, the coordinator picks the range expected to finish last and sends its worker a `Steal` request, with the idle worker's measured rate.
2. The victim knows exactly how far it has got and how fast it is going *right now* on this range. It keeps the share of its unstarted items that it can finish in the time the thief needs for the rest, cuts its range there, and answers with the new end. It refuses if fewer than 8 items would move.
3. The coordinator shortens the victim's pending range and sends the tail to the idle worker as a new range.

Design choices, and the problems they avoid:

- **The victim, not the coordinator, decides where to cut.** The coordinator only knows a worker's rate from past results, which is exactly wrong for a worker that has just slowed down. The victim measures its live pace on the current range.
- **The reply always arrives before the shortened result.** The worker computes in blocks of 4 items. Cutting the range and sending the result both happen under the range's lock and go out on the one ordered stream, so the coordinator never sees a result for a range it has not yet shortened.
- **Nothing is computed twice, and nothing is lost.** The two ranges are disjoint; if the thief dies, its tail is an ordinary range and is reassigned like any other; a frozen victim answers nothing and the request expires after 1 s.
- **Several idle workers share the work.** A worker that finds a request already in flight waits and tries again as soon as it is answered, so it can take over part of another thief's tail.
- **The event log stays readable.** Idle workers take a few leftover images in almost every job, so steals are summarized in one `STEAL` event at most every 5 seconds ("12 jobs, 230 images taken over: medium 200, tiny 30"); the first steals after a quiet period are logged at once.

It is on by default (`--work-stealing`, `WORK_STEALING`) and can be switched off from the dashboard. The approach combines range splitting from work-stealing runtimes (Cilk, Intel TBB) with progress-rate estimates from speculative execution in MapReduce (LATE), but splits instead of duplicating work.

For the full design, the evaluation and the measured results, see the project report; the measured data is in [`results/final/`](../results/final/), and the test cases in [`test-results.md`](test-results.md).
