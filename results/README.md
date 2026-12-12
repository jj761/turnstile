# Turnstile Benchmark Results

Promoted from the latest valid, unscaled runs (`scale_users = 1.0`, `sched_lag_p99 <= 100ms`, zero sustained CPU bottlenecks).

![Headline Comparison](headline.png)

## Summary Table

| Experiment | Description | Users | Served | App p50 / p99 (ms) | Timeouts | Order Inversions | Report |
|---|---|---:|---:|---:|---:|---:|---|
| **E0-direct** | Baseline overhead reference (direct via HAProxy :8001, 30% capacity) | 2599 | 2599 (100.00%) | 7.86 / 39.58 | 0 | 0 | [report](E0-direct/report.md) |
| **E0-off** | Turnstile overhead (mode=off, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 8.51 / 58.24 | 0 | 0 | [report](E0-off/report.md) |
| **E0-auto** | Turnstile overhead (mode=auto room inactive, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 7.64 / 33.92 | 0 | 0 | [report](E0-auto/report.md) |
| **E1-ramp** | Baseline knee discovery (direct via LB, linear ramp) | 18000 | 1028 (5.71%) | 12886.02 / 28475.39 | 15561 | 0 | [report](E1-ramp/report.md) |
| **E1** | Baseline collapse under results-day burst (direct to gradebook) | 30000 | 6333 (21.11%) | 16023.55 / 29704.19 | 209794 | 0 | [report](E1/report.md) |
| **E2b** | Limiter-only mode (no waiting room, 3 nodes, Gradient2) | 30000 | 20944 (69.81%) | 998.40 / 4894.72 | 0 | 0 | [report](E2b/report.md) |
| **E2** | Turnstile auto mode (adaptive gate + waiting room, 3 nodes) | 30000 | 28027 (96.88%) | 9.77 / 1398.78 | 0 | 0 | [report](E2/report.md) |
| **E3-fixed** | Limiter ablation: Fixed concurrency limit (25/node = 75 total) under DB slowdown | 9046 | 6550 (72.41%) | 678.91 / 2760.70 | 0 | 0 | [report](E3-fixed/report.md) |
| **E3-aimd** | Limiter ablation: AIMD concurrency limit (drop/timeout backoff) under DB slowdown | 9046 | 7437 (82.21%) | 2138.11 / 6729.73 | 0 | 0 | [report](E3-aimd/report.md) |
| **E3-gradient2** | Limiter ablation: Gradient2 latency-gradient limiter under DB slowdown | 9046 | 5375 (59.42%) | 571.90 / 2469.89 | 0 | 0 | [report](E3-gradient2/report.md) |
| **E4** | FIFO fairness, zero order inversions, and ETA accuracy (always mode) | 10153 | 10153 (100.00%) | 8.99 / 421.63 | 0 | 0 | [report](E4/report.md) |
| **E4-prequeue** | Pre-queue random lottery vs FCFS post-open fairness | 6000 | 6000 (100.00%) | 8.27 / 932.86 | 0 | 2319027 | [report](E4-prequeue/report.md) |
| **E5** | Abuse resistance, PoW cost curve, and token security verification | 10 | 10 (100.00%) | 0.00 / 0.00 | 0 | 0 | [report](E5/report.md) |
| **E6** | Chaos under load: leader kill, Redis outage + recovery, and upstream restart | 9752 | 9750 (99.98%) | 8.15 / 890.88 | 0 | 0 | [report](E6/report.md) |
