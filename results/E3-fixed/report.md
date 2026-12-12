# E3-fixed — Limiter ablation: Fixed concurrency limit (25/node = 75 total) under DB slowdown

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 9046 |
| Served | 6550 (72.41% of non-leavers) |
| Gave up | 2496 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 678.91 ms / 1690.62 ms / 2760.70 ms |
| Time-to-result p50 / p90 / p99 | 20558.50 ms / 35462.00 ms / 46768.10 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 3369 / 0 |
| Max goodput | 444.0 req/s |
| Sheds (429/503) | 63533 |
| Order inversions | 0 |
| Scheduling lag p99 | 4.95 ms |
| Measured knee (app p99 > 2s) | t=106s (1888 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
