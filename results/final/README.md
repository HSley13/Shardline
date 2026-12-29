# Measured results

Data from the runs reported in the project report. Every file was produced by Shardline itself.

## `pi-2026-12-27/` — Raspberry Pi 5

The deployed Docker cluster on a Raspberry Pi 5 (4 cores): four workers with declared speeds 100, 60, 25 and 10, each container capped at half a core, jobs of 1000 handwritten-digit images, and the client pausing 500 ms between jobs. The run started fresh at plan epoch 0. The four measured scenarios (static vs adaptive, slowdown and adaptation, crash, hang) were then started from the dashboard by a signed-in user.

| File | Contents |
|------|----------|
| `events.csv` | every join, re-balance (old → new shares and drift), reassignment, suspicion, death, recovery and scenario step |
| `throughput.csv` | per worker, every 5 s: state, measured images/s, assigned share, measured share, drift |
| `jobs.csv` | per job: submit time, latency, plan epoch, result, reassigned ranges, accuracy of the predictions |
| `scenario-results.json` | the numbers each scenario measured, as shown on the dashboard's results card |
| `config.json` | the coordinator's settings (secrets redacted) |

Summary: 209 jobs, all completed and verified; mean prediction accuracy 98.9 %. With one worker 3× slower, the median job latency was 1835 ms with a static plan and 1159 ms with adaptive re-balancing (−36.8 %); the best possible was 853 ms. A crash was detected after 0.05 s, with its range reassigned; a hang was detected after 6.0 s. No job failed.

## `pi-2026-12-29-work-stealing/` — Raspberry Pi 5, with work stealing

The same cluster, after work stealing was added. One measured scenario, *static vs adaptive vs stealing*: the medium worker is made 3× slower three times, with a fixed plan, with adaptive re-balancing, and with re-balancing plus work stealing. The files are as above (`jobs.csv`: 167 jobs, all completed and verified); `events.csv` includes one `STEAL` event per job in which idle workers took over part of another worker's range (this run predates v1.6.3, which summarizes steals at most every 5 s).

| Median job latency | Fixed plan | Adaptive | Adaptive + stealing |
|---|---|---|---|
| First 10 s after the slowdown | | 1782 ms | 852 ms |
| Once settled (15–40 s after) | 1851 ms | 1017 ms | 793 ms |

Normal latency was 672 ms and the best possible for the reduced capacity 805 ms. With stealing, the cluster reached the best possible latency, and did so immediately rather than after the re-balance. No job failed.

