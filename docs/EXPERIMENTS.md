# Turnstile Experiments & Methodology (`E0`–`E6`)

## Experimental Rigor & Open-Model Workload

Closed-loop load generators stall when upstream latency climbs, hiding **coordinated omission**. Turnstile's `crowd` generator uses a strictly open arrival model:

- Arrivals are pre-generated from a deterministic seed across four profile types (`results_day`, `ramp`, `steady`, `prequeue`) before `CROWD_T0`.
- A single monotonic timer goroutine pinned via `runtime.LockOSThread()` spawns virtual student journeys independently of upstream response times and measures scheduling lag (`sched_lag_p99_ms`).
- Every run records per-user timestamps (`users.csv`), 1-second buckets (`timeseries.csv`), container CPU/memory samples (`docker_stats.csv`), and Prometheus snapshots.
- `report` automatically marks any run **invalid** if `sched_lag_p99_ms > 100 ms` or if any Turnstile or HAProxy container exceeds 85% of its CPU quota across >=3 five-second samples.

### Container Resource Budgets (`deploy/compose/docker-compose.bench.yml`)

| Service | CPU Limit | Memory Limit | Role |
|---|---:|---:|---|
| `gradebook` | 1.0 | 512M | Fragile downstream origin (`200` workers, `30` PG pool) |
| `postgres` | 1.5 | 1536M | Seeded database (`50k` students, `2.4M` marks) |
| `redis` | 0.5 | 256M | Shared waiting-room coordinator |
| `turnstile` (each) | 0.75 | 256M | Edge proxy + controller (`1`–`3` replicas) |
| `haproxy` | 1.5 | 256M | Testbed L7 round-robin load balancer |
| `crowd` | 4.0 | 3072M | Open-model benchmark client |

## Results Analysis

### `E0` — Proxy Overhead Under Healthy Load (30% Capacity)
Direct baseline (`E0-direct`), pass-through (`E0-off`), and inactive waiting-room (`E0-auto`) all served `2,599 / 2,599` (100.00%) users with `0` timeouts. Median latency stayed within noise (`7.86 ms` direct vs `8.51 ms` off vs `7.64 ms` auto; p99 `39.58 ms` vs `33.92 ms`), confirming negligible steady-state overhead.

### `E1-ramp` & `E1` — Origin Capacity Knee & Results-Day Collapse
In `E1-ramp`, Gradebook sustained up to `598 req/s` peak goodput before p99 breached 2s at **`t = 37s` (`1,742` concurrent users)**. Under the 30,000-user results-day burst (`E1`, 6,000-user 30s spike + 24,000 over 600s), direct Gradebook collapsed into retry/timeout storms: only **`6,333` (21.11%)** completed while suffering **`209,794` client timeouts** and **`29,704.19 ms` p99** latency.

### `E2b` vs `E2` — Adaptive Gate Alone vs Gate + Waiting Room
- **`E2b` (Limiter-only, Gradient2, 3 nodes):** Eliminated all client timeouts (`0` vs `209,794`) and cut p99 6× to `4,894.72 ms`, serving **`20,944` (69.81%)** users — while shedding excess demand as `503` retries.
- **`E2` (`auto` mode = Gate + Waiting Room, 3 nodes):** Detected spike pressure automatically, transitioned visitors cleanly into the virtual waiting room, and drained the queue steadily. **`28,027` (96.88% of non-leavers; 1,071 voluntary abandonments)** succeeded with **`0` client timeouts**, **`9.77 ms` p50**, **`1,398.78 ms` p99**, and **`0` order inversions**.

### `E3` — Limiter Ablation Under Injected Database Slowdown
During a 90s steady arrival test (`9,046` users) with a 25-second `180 ms` injected Gradebook delay (`t = 30..55s`):
- **`E3-fixed` (`25/node`):** `p50 = 678.91 ms`, `p99 = 2,760.70 ms`, `72.41%` served.
- **`E3-aimd`:** Waited for 5s drop/timeout signals, inflating latency to `p50 = 2,138.11 ms`, `p99 = 6,729.73 ms`.
- **`E3-gradient2`:** Observed the RTT gradient immediately and contracted limit proactively, achieving the lowest tail latency (**`p50 = 571.90 ms`, `p99 = 2,469.89 ms`**) and highest peak goodput (**`751 req/s`**).

### `E4` & `E4-prequeue` — Fairness, Zero Order Inversions & Lottery
- **`E4` (`always` mode, `10,153` arrivals over 60s):** `100.00%` served (`p50 = 8.99 ms`, `p99 = 421.63 ms`, `0` timeouts) with **`0` order inversions** verified in `O(n log n)` via Fenwick tree.
- **`E4-prequeue` (`3,000` pre-open + `3,000` post-open):** `100.00%` served (`p50 = 8.27 ms`, `p99 = 932.86 ms`). Within the pre-open cohort, Fisher-Yates lottery yielded **Spearman `rho = 0.0294`** (`|rho| < 0.05`) while placing all pre-queue lottery tickets strictly ahead of post-open FCFS joiners (`prequeue_ordered = true`).

### `E5` & `E6` — Security Verification & Chaos Resilience
- **`E5` (`crowd abuse`):** Passed 10/10 adversarial tests (forged ticket/pass rejection, device mismatch, 16-bit PoW bypass, nonce replay, open-redirect sanitization, header/cookie hygiene, double-redeem prevention, GCRA rate limiting, and admin auth enforcement) alongside the 16–22 bit PoW solve-cost curve.
- **`E6` (Chaos under load, `9,752` users):** Survived killing the active Turnstile leader at `t = 25s` (failover <= 4s), killing Redis for 20s at `t = 50..70s` (existing pass holders kept browsing via local HMAC while waiting visitors waited cleanly), and restarting Gradebook at `t = 90s` — completing **`9,750 / 9,752` (`99.98%` served)** with **`0` client timeouts** and **`0` order inversions**.

See [results/README.md](../results/README.md) and per-experiment `results/E*/report.md` for detailed charts (`users.png`, `latency.png`, `throughput.png`, `served_cdf.png`, `ttr_cdf.png`).
