# E3-aimd — Limiter ablation: AIMD concurrency limit (drop/timeout backoff) under DB slowdown

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 9046 |
| Served | 7437 (82.21% of non-leavers) |
| Gave up | 1609 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 2138.11 ms / 4775.94 ms / 6729.73 ms |
| Time-to-result p50 / p90 / p99 | 27453.00 ms / 47932.60 ms / 62221.20 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 3983 / 0 |
| Max goodput | 478.0 req/s |
| Sheds (429/503) | 56443 |
| Order inversions | 0 |
| Scheduling lag p99 | 5.04 ms |
| Measured knee (app p99 > 2s) | t=28s (2087 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
