# Turnstile

**Turnstile** is a horizontally scalable Go reverse proxy with an adaptive per-request concurrency limiter and a Redis-backed virtual waiting room that protects fragile backend services from severe traffic spikes.

![Turnstile Headline Comparison](results/headline.png)

## Why Turnstile?

Under sudden overload (e.g., exam results release or ticket drops), unprotected web servers collapse into timeout cascades and retry storms (`E1`: **21.11% served**, **209,794 client timeouts**, **29.7s p99 latency**). Pure concurrency limiters save the backend from collapse (`E2b`: **0 timeouts**), but force visitors into blind `503` retry races (`69.81%` served).

Turnstile pairs a fast local adaptive concurrency gate (`Gradient2`) with an automatically activated, Redis-coordinated virtual waiting room (`E2`):

- **96.88% of non-leavers served** (28,027 / 30,000; 1,071 voluntary queue abandons), **0 client timeouts**
- **9.77 ms p50 / 1,398.78 ms p99** application latency under a 30,000-user spike (vs **16,024 ms p50 / 29,704 ms p99** unprotected)
- **Zero order inversions** across 10,153 queued arrivals (`E4`)
- **Pre-queue Fisher-Yates lottery** with near-zero arrival correlation (`rho = 0.0294`, `E4-prequeue`)
- **Resilient under chaos** (`E6`: Turnstile leader kill + 20s Redis outage + upstream restart -> **99.98% served**, **0 order inversions**)

## Quickstart

Prerequisites: Go `1.27+`, Docker Desktop / Compose, and [`task`](https://taskfile.dev).

```bash
# 1. Start the full stack (Redis, Postgres, Gradebook, 3-node-capable Turnstile, HAProxy, Prometheus)
task up

# 2. Seed Gradebook (50,000 students, 48 courses, 2.4M marks)
task seed

# 3. Verify end-to-end waiting room + load generator flow
task smoke

# 4. Launch live Grafana dashboards at http://localhost:3000
task grafana
```

Endpoints when running:
- **Protected Portal:** `http://localhost:8080`
- **Direct Gradebook (unprotected baseline):** `http://localhost:8001`
- **Turnstile Admin UI & Metrics:** `http://localhost:9091/admin/ui` and `http://localhost:9091/metrics`
- **Prometheus & Grafana:** `http://localhost:9090` and `http://localhost:3000`

## Benchmark Summary (`E0`–`E6`)

All experiments use the open-model `crowd` workload generator scheduled on a pinned monotonic timer thread, validated against scheduling lag (`p99 <= 100 ms`) and container CPU headroom (`<= 85%`).

| Experiment | Description | Users | Served | App p50 / p99 (ms) | Timeouts | Order Inversions | Report |
|---|---|---:|---:|---:|---:|---:|---|
| **E0-direct** | Baseline overhead reference (direct via HAProxy :8001, 30% capacity) | 2599 | 2599 (100.00%) | 7.86 / 39.58 | 0 | 0 | [E0-direct](results/E0-direct/report.md) |
| **E0-off** | Turnstile overhead (mode=off, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 8.51 / 58.24 | 0 | 0 | [E0-off](results/E0-off/report.md) |
| **E0-auto** | Turnstile overhead (mode=auto room inactive, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 7.64 / 33.92 | 0 | 0 | [E0-auto](results/E0-auto/report.md) |
| **E1-ramp** | Baseline knee discovery (direct via LB, linear ramp) | 18000 | 1028 (5.71%) | 12886.02 / 28475.39 | 15561 | 0 | [E1-ramp](results/E1-ramp/report.md) |
| **E1** | Baseline collapse under results-day burst (direct to gradebook) | 30000 | 6333 (21.11%) | 16023.55 / 29704.19 | 209794 | 0 | [E1](results/E1/report.md) |
| **E2b** | Limiter-only mode (no waiting room, 3 nodes, Gradient2) | 30000 | 20944 (69.81%) | 998.40 / 4894.72 | 0 | 0 | [E2b](results/E2b/report.md) |
| **E2** | Turnstile auto mode (adaptive gate + waiting room, 3 nodes) | 30000 | 28027 (96.88%) | 9.77 / 1398.78 | 0 | 0 | [E2](results/E2/report.md) |
| **E3-fixed** | Limiter ablation: Fixed concurrency limit (25/node = 75 total) under DB slowdown | 9046 | 6550 (72.41%) | 678.91 / 2760.70 | 0 | 0 | [E3-fixed](results/E3-fixed/report.md) |
| **E3-aimd** | Limiter ablation: AIMD concurrency limit (drop/timeout backoff) under DB slowdown | 9046 | 7437 (82.21%) | 2138.11 / 6729.73 | 0 | 0 | [E3-aimd](results/E3-aimd/report.md) |
| **E3-gradient2** | Limiter ablation: Gradient2 latency-gradient limiter under DB slowdown | 9046 | 5375 (59.42%) | 571.90 / 2469.89 | 0 | 0 | [E3-gradient2](results/E3-gradient2/report.md) |
| **E4** | FIFO fairness, zero order inversions, and ETA accuracy (always mode) | 10153 | 10153 (100.00%) | 8.99 / 421.63 | 0 | 0 | [E4](results/E4/report.md) |
| **E4-prequeue** | Pre-queue random lottery vs FCFS post-open fairness | 6000 | 6000 (100.00%) | 8.27 / 932.86 | 0 | 2319027 | [E4-prequeue](results/E4-prequeue/report.md) |
| **E5** | Abuse resistance, PoW cost curve, and token security verification | 10 | 10 (100.00%) | 0.00 / 0.00 | 0 | 0 | [E5](results/E5/report.md) |
| **E6** | Chaos under load: leader kill, Redis outage + recovery, and upstream restart | 9752 | 9750 (99.98%) | 8.15 / 890.88 | 0 | 0 | [E6](results/E6/report.md) |

## Documentation

- [Architecture](docs/ARCHITECTURE.md) — Topology, request path, Redis Lua schema, fenced leader election, and failure modes
- [Algorithms](docs/ALGORITHMS.md) — Fixed/AIMD/Gradient2 concurrency limiters, cooldown-damped admission controller, Fisher-Yates pre-queue, GCRA, and PoW
- [Experiments](docs/EXPERIMENTS.md) — Methodology, container resource budgets, validity checks, and full E0–E6 analysis
- [Security](docs/SECURITY.md) — Threat model, HMAC tokens, device binding, PoW cost curve, XFF/IPv6 rate limiting, and fuzzing
- [Operations](docs/OPERATIONS.md) — Configuration, secrets/key rotation, admin API, and incident playbooks

## Testing & Verification

```bash
task check             # gofmt, go vet, golangci-lint, and unit + property tests
task test:race         # full -race suite inside golang:1.27.4 container
task test:integration  # Postgres, Redis/Lua, and multi-node HTTP cookie-jar tests
task fuzz              # 30s Go fuzzing across token, return-path, join JSON, and clientip
task bench:all         # reproduce full E0-E6 benchmark suite
```

## License

[MIT](LICENSE)
