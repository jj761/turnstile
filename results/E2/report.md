# E2 — Turnstile auto mode (adaptive gate + waiting room, 3 nodes)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 30000 |
| Served | 28027 (96.88% of non-leavers) |
| Gave up | 902 |
| Left queue | 1071 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 9.77 ms / 786.43 ms / 1398.78 ms |
| Time-to-result p50 / p90 / p99 | 314973.00 ms / 422350.00 ms / 429838.70 ms |
| Wait in room p50 / p90 / p99 | 313901.00 ms / 414198.00 ms / 419698.60 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 15106 / 14442 |
| Max goodput | 586.0 req/s |
| Sheds (429/503) | 25131 |
| Order inversions | 0 |
| Scheduling lag p99 | 7.42 ms |
| ETA median absolute error | 42.39% |
| Measured knee (app p99 > 2s) | t=47s (5830 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
