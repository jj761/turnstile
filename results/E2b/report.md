# E2b — Limiter-only mode (no waiting room, 3 nodes, Gradient2)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 30000 |
| Served | 20944 (69.81% of non-leavers) |
| Gave up | 9056 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 998.40 ms / 4130.81 ms / 4894.72 ms |
| Time-to-result p50 / p90 / p99 | 26207.00 ms / 41718.70 ms / 54687.28 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 4999 / 0 |
| Max goodput | 593.0 req/s |
| Sheds (429/503) | 211192 |
| Order inversions | 0 |
| Scheduling lag p99 | 5.76 ms |
| Measured knee (app p99 > 2s) | t=103s (3409 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
