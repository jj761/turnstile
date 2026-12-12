# E3-gradient2 — Limiter ablation: Gradient2 latency-gradient limiter under DB slowdown

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 9046 |
| Served | 5375 (59.42% of non-leavers) |
| Gave up | 3671 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 571.90 ms / 2085.89 ms / 2469.89 ms |
| Time-to-result p50 / p90 / p99 | 21993.00 ms / 35290.00 ms / 45423.52 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 3445 / 0 |
| Max goodput | 751.0 req/s |
| Sheds (429/503) | 65910 |
| Order inversions | 0 |
| Scheduling lag p99 | 4.10 ms |
| Measured knee (app p99 > 2s) | t=34s (2458 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
