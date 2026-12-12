# E4 — FIFO fairness, zero order inversions, and ETA accuracy (always mode)

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 10153 |
| Served | 10153 (100.00% of non-leavers) |
| Gave up | 0 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 8.99 ms / 141.18 ms / 421.63 ms |
| Time-to-result p50 / p90 / p99 | 111115.00 ms / 178226.80 ms / 191365.36 ms |
| Wait in room p50 / p90 / p99 | 102240.00 ms / 169271.60 ms / 182087.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 8297 / 7725 |
| Max goodput | 465.0 req/s |
| Sheds (429/503) | 12 |
| Order inversions | 0 |
| Scheduling lag p99 | 4.17 ms |
| ETA median absolute error | 32.88% |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)
