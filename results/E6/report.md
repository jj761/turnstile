# E6 — Chaos under load: leader kill, Redis outage + recovery, and upstream restart

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 9752 |
| Served | 9750 (99.98% of non-leavers) |
| Gave up | 2 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 8.15 ms / 612.86 ms / 890.88 ms |
| Time-to-result p50 / p90 / p99 | 69529.50 ms / 175842.20 ms / 189067.16 ms |
| Wait in room p50 / p90 / p99 | 45308.50 ms / 166693.10 ms / 179824.71 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 5673 / 4840 |
| Max goodput | 413.0 req/s |
| Sheds (429/503) | 17826 |
| Order inversions | 0 |
| Scheduling lag p99 | 4.01 ms |
| ETA median absolute error | 48.03% |
| Measured knee (app p99 > 2s) | t=47s (2544 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
