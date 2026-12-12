# E1 — Baseline collapse under results-day burst (direct to gradebook)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 30000 |
| Served | 6333 (21.11% of non-leavers) |
| Gave up | 23667 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 16023.55 ms / 29245.44 ms / 29704.19 ms |
| Time-to-result p50 / p90 / p99 | 87629.00 ms / 302426.80 ms / 415388.44 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 209794 |
| Peak users in system / waiting | 22898 / 0 |
| Max goodput | 1268.0 req/s |
| Sheds (429/503) | 0 |
| Order inversions | 0 |
| Scheduling lag p99 | 8.05 ms |
| Measured knee (app p99 > 2s) | t=13s (2635 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
