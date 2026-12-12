# E5 — Abuse resistance, PoW cost curve, and token security verification

## Summary Metrics

| Metric | Value |
|---|---|
| Users | 10 |
| Served | 10 (100.00% of non-leavers) |
| Gave up | 0 |
| Left queue | 0 |
| Incomplete | 0 |
| App latency p50 / p95 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Time-to-result p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Wait in room p50 / p90 / p99 | 0.00 ms / 0.00 ms / 0.00 ms |
| Client timeouts | 0 |
| Peak users in system / waiting | 0 / 0 |
| Max goodput | 0.0 req/s |
| Sheds (429/503) | 0 |
| Order inversions | 0 |
| Scheduling lag p99 | 0.00 ms |

## Charts

![Users](users.png)

![Latency](latency.png)

![Throughput](throughput.png)

![Served CDF](served_cdf.png)

![Time to Result CDF](ttr_cdf.png)

## Adversarial Security Checks

| Check | Status | Detail |
|---|---|---|
| forged_ticket | PASS | http=200 status=no_ticket |
| forged_pass | PASS | http=200 room=true |
| pow_bypass | PASS | bits=16 http=403 |
| nonce_replay | PASS | first=200 second=403 |
| device_mismatch | PASS | status=no_ticket |
| open_redirect | PASS | admitted=true redirect="/" |
| header_hygiene | PASS | http=200 leaked=false |
| double_redeem | PASS | admitted=true |
| gcra_rate_limit | PASS | 429_count=70/90 |
| admin_auth_required | PASS | http=401 |

## Proof-of-Work Cost Curve

| Bits | Samples | Mean Solve (ms) | Hashes/s | Joins/s (1 core) |
|---|---|---|---|---|
| 16 | 40 | 8.66 | 6996039 | 115.44 |
| 18 | 12 | 42.41 | 6962480 | 23.58 |
| 20 | 4 | 115.38 | 6911700 | 8.67 |
| 22 | 2 | 193.17 | 6943724 | 5.18 |

![PoW Solve Cost](pow_cost.png)
