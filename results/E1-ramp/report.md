# E1-ramp — Baseline knee discovery (direct via LB, linear ramp)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 18000 |
| Served | 1028 (5.71% of non-leavers) |
| Gave up | 15569 |
| Left queue | 0 |
| Incomplete | 1403 |
| App latency p50 / p95 / p99 | 12886.02 ms / 27361.28 ms / 28475.39 ms |
| Time-to-result p50 / p90 / p99 | 58735.00 ms / 73407.20 ms / 76686.06 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 15561 |
| Peak users in system / waiting | 18000 / 0 |
| Max goodput | 598.0 req/s |
| Sheds (429/503) | 0 |
| Order inversions | 0 |
| Scheduling lag p99 | 4.16 ms |
| Measured knee (app p99 > 2s) | t=37s (1742 concurrent users) |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
