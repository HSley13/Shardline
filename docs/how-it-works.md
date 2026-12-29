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

A worker can join at any time, with no restart and no configuration on the coordinator. It dials out, says hello with its name and speed, and the coordinator re-plans at once, estimating the newcomer's throughput from its declared speed until real measurements arrive; the drift loop then corrects the estimate. A worker started with `--speed auto` measures its own speed with a two-second benchmark, and the dashboard marks it *real machine*. Because the scheduler ranks and splits by measured throughput, a real laptop and the emulated Pi workers are compared in the same unit (images per second), whatever their declared scores. `deploy/deploy.sh <host> join` does this from your own computer, through an SSH tunnel to the host (see the [user guide](guide.md#a-permanent-cluster-on-a-server-or-raspberry-pi)).

A new plan, whether from a join, a failure or drift, applies from the next job; work already running moves only when its worker fails. Letting an idle worker take over the rest of a slow worker's range inside a job (work stealing) is the planned next step.

For the full design, the evaluation and the measured results, see the project report; the measured data is in [`results/final/`](../results/final/), and the test cases in [`test-results.md`](test-results.md).
