# E0-direct — Baseline overhead reference (direct via HAProxy :8001, 30% capacity)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 2599 |
| Served | 2599 (100.00% of non-leavers) |
| Gave up | 0 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 7.86 ms / 28.51 ms / 39.58 ms |
| Time-to-result p50 / p90 / p99 | 8996.00 ms / 11327.00 ms / 12434.02 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 444 / 0 |
| Max goodput | 121.0 req/s |
| Sheds (429/503) | 0 |
| Order inversions | 0 |
| Scheduling lag p99 | 1.63 ms |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
