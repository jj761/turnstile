# E4-prequeue — Pre-queue random lottery vs FCFS post-open fairness

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 6000 |
| Served | 6000 (100.00% of non-leavers) |
| Gave up | 0 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 8.27 ms / 561.15 ms / 932.86 ms |
| Time-to-result p50 / p90 / p99 | 91428.00 ms / 133616.90 ms / 142443.06 ms |
| Wait in room p50 / p90 / p99 | 82252.00 ms / 124592.80 ms / 132920.33 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 5564 / 4516 |
| Max goodput | 381.0 req/s |
| Sheds (429/503) | 273 |
| Order inversions | 2319027 |
| Scheduling lag p99 | 2.78 ms |
| ETA median absolute error | 34.62% |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
