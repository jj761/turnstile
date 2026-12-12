# Turnstile

**Turnstile** is a horizontally scalable Go reverse proxy with an adaptive per-request concurrency limiter and a Redis-coordinated virtual waiting room designed to protect fragile stateful backends from sudden traffic spikes.

![Turnstile Queue & Admin Execution Demo](docs/media/turnstile-queue-demo.gif)

---

## Why Turnstile?

Under severe flash crowds (such as university examination result releases or ticket drops), unprotected stateful applications collapse into thread/DB-pool exhaustion, retry storms, and cascading timeouts (`E1`: **21.11% served**, **209,794 client timeouts**, **29.7s p99 latency**). Pure concurrency limiters protect the backend (`E2b`: **0 timeouts**), but force visitors into blind HTTP `503` retry loops (**69.81% served**).

Turnstile combines a fast local adaptive concurrency gate (`Gradient2` / `AIMD` / `Fixed`) with a distributed, Redis-coordinated virtual waiting room (`E2`):

- **96.88% of non-leavers served** (28,027 / 30,000; 1,071 voluntary queue abandons), **0 client timeouts**
- **9.77 ms p50 / 1,398.78 ms p99** application latency under a 30,000-user spike (vs **16,023.55 ms p50 / 29,704.19 ms p99** unprotected)
- **Zero order inversions** across 10,153 queued arrivals (`E4`)
- **Pre-queue Fisher-Yates lottery** with near-zero arrival-order correlation (`E4-prequeue`)
- **Resilient under chaos** (`E6`: Turnstile leader kill + 20s Redis outage + upstream restart -> **99.98% served**, **0 order inversions**)

![Turnstile Headline Comparison](results/headline.png)

---

## Live End-to-End Walkthrough

### 1. Student Portal Execution (Protected by Turnstile + Seeded Postgres)

Full login -> Semester 8 transcript -> 8-semester consolidated marksheet flow against Postgres seeded with **50,000 students** and **2,400,000 course marks**:

![Gradebook Portal End-to-End Walkthrough](docs/media/portal-walkthrough.gif)

> Video recordings: [`docs/media/portal-walkthrough.mp4`](docs/media/portal-walkthrough.mp4) and [`docs/media/turnstile-queue-demo.mp4`](docs/media/turnstile-queue-demo.mp4)

### 2. Web Surfaces & Live Screenshots

All portal, waiting-room, capacity-shield, and admin cockpit views share the **Institutional Archival Ledger** interface—parchment surfaces, crisp hairline tables, tabular telemetry, strict Content Security Policy isolation on the waiting room, and responsive `390px` mobile layouts.

| Surface | URL | Purpose | Preview |
|---|---|---|---|
| **Northfield Results Portal** | `http://localhost:8080` | Protected Gradebook student transcript app (`50,000` students, `2.4M` marks) | [portal-home.png](docs/media/portal-home.png) |
| **Student Sign-In & Ledger** | `http://localhost:8080/login` -> `/results` -> `/results/marksheet` | Bcrypt authentication, Semester SGPA/CGPA/Class Rank, full 8-semester ledger | [portal-results.png](docs/media/portal-results.png) |
| **Turnstile Waiting Room** | `http://localhost:8080` (during queue/overload) | Live SSE + adaptive polling terminal, WebWorker SHA-256 PoW, FIFO queue counter (`< 30 KiB` bundle, strict CSP) | [waiting-room.png](docs/media/waiting-room.png) |
| **Turnstile Operations Cockpit** | `http://localhost:9091/admin/ui` | Bearer-authenticated real-time control room (`mode`, rate bounds, pause/resume/reset, canvas telemetry) | [admin-cockpit.png](docs/media/admin-cockpit.png) |
| **Grafana Live Telemetry** | `http://localhost:3000` | Pre-provisioned 6-panel Turnstile & Gradebook observability dashboard | [grafana-telemetry.png](docs/media/grafana-telemetry.png) |
| **Prometheus Scrape Pools** | `http://localhost:9090/targets` | Scrapes all `turnstile` and `gradebook` instances at 1s/5s intervals | [prometheus-targets.png](docs/media/prometheus-targets.png) |

<details>
<summary>Visual Gallery: Desktop & Mobile Screenshots across Portal, Queue Terminal, Admin Cockpit & Observability</summary>

#### Northfield Institute of Technology — Results Portal
![Portal Home Desktop](docs/media/portal-home.png)

#### Student Authentication (`NIT2024-00001` .. `NIT2024-50000`)
![Portal Login](docs/media/portal-login.png)

#### Semester 8 Transcript & Class Rank (`DENSE_RANK` + SGPA/CGPA)
![Semester 8 Results](docs/media/portal-results.png)

#### Consolidated 8-Semester Marksheet
![Consolidated Marksheet](docs/media/portal-marksheet.png)

#### Turnstile Waiting Room Terminal (Desktop & 390px Mobile)
| Desktop (`1440px`) | Mobile (`390px`) |
|---|---|
| ![Waiting Room Desktop](docs/media/waiting-room.png) | ![Waiting Room Mobile](docs/media/waiting-room-mobile.png) |

#### Portal Mobile (`390px`) & Live Operations Cockpit (`:9091/admin/ui`)
| Portal Mobile (`390px`) | Operations Cockpit (`:9091/admin/ui`) |
|---|---|
| ![Portal Home Mobile](docs/media/portal-home-mobile.png) | ![Turnstile Admin Cockpit](docs/media/admin-cockpit.png) |

#### Grafana Telemetry Dashboard & Prometheus Scrape Targets
| Grafana Dashboard (`:3000`) | Prometheus Targets (`:9090`) |
|---|---|
| ![Grafana Live Telemetry](docs/media/grafana-telemetry.png) | ![Prometheus Targets](docs/media/prometheus-targets.png) |

</details>

---

## Working Features

### Reverse Proxy & Adaptive Concurrency Gate (`internal/proxy`, `internal/gate`)
- **Multiple Admission Limiters (`fixed`, `aimd`, `gradient2`)**: Measures upstream request RTT per response without background probe overhead, adjusting per-node concurrency bounds dynamically.
- **Overload Shedding**: Returns strict CSP-compliant HTTP `503 Service Unavailable` (`busy.html` + `busy.css`) for HTML clients with automatic retry cadence, or JSON `{"error":"busy","retry_after":2}` for API callers.
- **Header & Cookie Hygiene**: Strips all incoming `X-Turnstile-*` headers and `ts_*` cookies before forwarding to upstream, and strips `X-Turnstile-*` from upstream responses.
- **Fail-Open / Degraded Modes**: Supports `off`, `limiter`, `auto`, and `always` operational modes, plus `bypass_paths` (such as `/healthz` and static CSS) routed through the gate.

### Virtual Waiting Room (`internal/room`)
- **Real-Time Queue Streaming**: Uses Server-Sent Events (`/ __turnstile/events`) with jittered exponential backoff polling fallback (`/ __turnstile/status`) so browsers track exact ticket `#seq`, requests ahead, ETA, and admission state live.
- **Edge Proof-of-Work Challenge**: Dedicated WebWorker (`pow-worker.js` + `sha256.js`) solves adaptive-difficulty SHA-256 hashcash challenges (`pow_base_bits` scaling up smoothly under elevated queue pressure) without blocking the UI thread.
- **Pre-Queue Randomization (`Fisher-Yates`)**: Prevents F5 camping before doors open by randomizing pre-queue holding tickets at opening time (`E4-prequeue`).
- **Lightweight Strict-CSP Bundle**: Entire waiting room (`room.html`, `room.css`, `room.js`, `pow-worker.js`, `sha256.js`) compiles into `embed.FS` under the **30 KiB** total size budget (`TestWebAssetsUnderBudget`) with zero external fonts, CDN calls, or inline scripts.
- **Sliding Pass Refresh & Device Binding**: Signed HMAC-SHA256 `ts_pass` cookies bind passes to device identifiers and refresh transparently while navigating the upstream portal.

### Distributed Redis Coordinator & Fencing (`internal/queue`, `internal/controller`)
- **Atomic Redis Lua Scripts**: Enforces single-RTT queue joins, monotone cursor advancement, ticket state lookup, and HyperLogLog (`PFADD`/`PFCOUNT`) active-user tracking.
- **Leased Leader Election**: Turnstile nodes contend for a short TTL Redis leader lock with fencing tokens; only the active leader computes cluster admission rates and advances `served_upto`.
- **Cooldown-Damped Auto Activation**: Smoothly engages waiting-room mode under sustained gate queueing/RTT degradation and holds hysteresis cooldowns to prevent flap oscillation (`E6`).

### Target Upstream Application: Northfield Gradebook (`internal/gradebook`, `cmd/gradebook`)
- **Full Seeded Relational Schema (`Postgres 17`)**: Stores **50,000 students**, **48 courses**, and **2,400,000 marks** across 8 semesters.
- **Real Student Workflows**:
  - `GET /`: Portal landing & release bulletin
  - `GET/POST /login`: Roll number authentication (`NIT2024-00001` .. `NIT2024-50000`, password `pass-<roll_no>`) verified with `bcrypt`
  - `GET /results?sem=8`: Term SGPA, overall CGPA, live `DENSE_RANK()` class standing, and course breakdown
  - `GET /results/marksheet`: Consolidated 8-semester academic ledger
  - `POST /logout`: Session invalidation
- **Intentional Fragility & Chaos Hooks (`AdminListen :9082`)**: Configurable worker semaphore, bounded DB connection pool, Postgres session persistence, and runtime chaos injection (`cpu_multiplier`, `extra_latency_ms`, `error_rate`) for realistic overload experiments.

### Operations Cockpit & Observability (`internal/admin`, `deploy/grafana`, `deploy/prometheus`)
- **Web Admin Console (`http://localhost:9091/admin/ui`)**: Bearer-token-authenticated SPA rendered cleanly via HAProxy `:9091` across single or multi-replica Turnstile deployments; supports live mode switching, min/max admission rate tuning, release pause/resume, queue reset, and 1-second canvas telemetry charts.
- **Prometheus & Grafana Stack (`:9090`, `:3000`)**: Tracks request outcomes, upstream RTT histograms, gate limits/inflight/waiters, admission rate, redeem ratios, PoW bit difficulty, Gradebook worker saturation, and Postgres connection wait queues.

---

## Architecture Overview

```
                    +-----------------------+
   Client Traffic ->|  HAProxy (:8080 /     |
                    |  :9091 Admin)         |
                    +-----------+-----------+
                                | round-robin
          +---------------------+---------------------+
          v                                           v
+-------------------+                       +-------------------+
|  Turnstile Node 1 |                       |  Turnstile Node N |
|  - Proxy & Hygiene|                       |  - Proxy & Hygiene|
|  - Gradient2 Gate |                       |  - Gradient2 Gate |
|  - SSE + PoW Room |                       |  - SSE + PoW Room |
|  - HMAC Pass Auth |                       |  - HMAC Pass Auth |
+---------+---------+                       +---------+---------+
          |                                           |
          +------------+-------------+----------------+
                       |             |
                       v             v
              +--------------+  +-----------------------+
              |  Redis 7.4   |  | Northfield Gradebook  |
              |  - Lua Queue |  | (:8081 app / :9082    |
              |  - HLL Active|  |  admin & metrics)     |
              |  - Leases    |  +-----------+-----------+
              +--------------+              |
                                            v
                                  +-------------------+
                                  |  Postgres 17      |
                                  |  50k students     |
                                  |  2.4M marks       |
                                  +-------------------+
```

For full internals, see:
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) — Request path, Redis Lua schema, fenced leader election, and failure modes
- [docs/ALGORITHMS.md](docs/ALGORITHMS.md) — Fixed/AIMD/Gradient2 limiters, admission controller, Fisher-Yates pre-queue, GCRA rate limiting, and SHA-256 PoW
- [docs/EXPERIMENTS.md](docs/EXPERIMENTS.md) — Methodology, container resource budgets, validity checks, and E0–E6 deep dive
- [docs/SECURITY.md](docs/SECURITY.md) — Threat model, HMAC tokens, device binding, PoW cost curve, XFF/IPv6 rate limiting, and fuzzing
- [docs/OPERATIONS.md](docs/OPERATIONS.md) — Configuration reference, key rotation, admin API (`TURNSTILE_ADMIN_TOKEN`), and incident playbooks

---

## Quickstart

Prerequisites: Go `1.27+`, Docker Desktop / Compose, and [`task`](https://taskfile.dev).

```bash
# 1. Start the full stack (Postgres, Redis, Gradebook, Turnstile, HAProxy, Prometheus)
task up

# 2. Seed Gradebook (50,000 students, 48 courses, 2,400,000 marks)
task seed

# 3. Verify waiting room + Gradebook end-to-end under simulated load
task smoke

# 4. Launch live Grafana dashboards at http://localhost:3000
task grafana
```

### Live Endpoints & Sample Credentials

- **Protected Portal (`Turnstile` -> `Gradebook`):** `http://localhost:8080`
- **Direct Gradebook (unprotected baseline):** `http://localhost:8001`
- **Turnstile Admin Cockpit & Metrics:** `http://localhost:9091/admin/ui` (`TURNSTILE_ADMIN_TOKEN=dev-admin-token-change-me` in local Compose)
- **Grafana:** `http://localhost:3000`
- **Prometheus:** `http://localhost:9090`
- **Sample Seeded Student Login:** Roll `NIT2024-00001` .. `NIT2024-50000` with Password `pass-<roll_no>` (e.g., `NIT2024-00001` / `pass-NIT2024-00001`)

---

## Benchmark Summary (`E0`–`E6`)

All promoted experiments use the open-model `crowd` workload generator scheduled on a pinned monotonic timer thread and validated against scheduling lag (`p99 <= 100 ms`) and container CPU headroom (`<= 85%`).

| Experiment | Description | Users | Served | App p50 / p99 (ms) | Timeouts | Order Inversions | Report |
|---|---|---:|---:|---:|---:|---:|---|
| **E0-direct** | Baseline overhead reference (direct via HAProxy :8001, 30% capacity) | 2599 | 2599 (100.00%) | 7.86 / 39.58 | 0 | 0 | [E0-direct](results/E0-direct/report.md) |
| **E0-off** | Turnstile overhead (`mode=off`, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 8.51 / 58.24 | 0 | 0 | [E0-off](results/E0-off/report.md) |
| **E0-auto** | Turnstile overhead (`mode=auto` room inactive, 3 nodes, 30% capacity) | 2599 | 2599 (100.00%) | 7.64 / 33.92 | 0 | 0 | [E0-auto](results/E0-auto/report.md) |
| **E1-ramp** | Baseline knee discovery (direct via LB, linear ramp) | 18000 | 1028 (5.71%) | 12886.02 / 28475.39 | 15561 | 0 | [E1-ramp](results/E1-ramp/report.md) |
| **E1** | Baseline collapse under results-day burst (direct to gradebook) | 30000 | 6333 (21.11%) | 16023.55 / 29704.19 | 209794 | 0 | [E1](results/E1/report.md) |
| **E2b** | Limiter-only mode (no waiting room, 3 nodes, Gradient2) | 30000 | 20944 (69.81%) | 998.40 / 4894.72 | 0 | 0 | [E2b](results/E2b/report.md) |
| **E2** | Turnstile `auto` mode (adaptive gate + waiting room, 3 nodes) | 30000 | 28027 (96.88%) | 9.77 / 1398.78 | 0 | 0 | [E2](results/E2/report.md) |
| **E3-fixed** | Limiter ablation: Fixed concurrency limit (25/node = 75 total) under DB slowdown | 9046 | 6550 (72.41%) | 678.91 / 2760.70 | 0 | 0 | [E3-fixed](results/E3-fixed/report.md) |
| **E3-aimd** | Limiter ablation: AIMD concurrency limit (drop/timeout backoff) under DB slowdown | 9046 | 7437 (82.21%) | 2138.11 / 6729.73 | 0 | 0 | [E3-aimd](results/E3-aimd/report.md) |
| **E3-gradient2** | Limiter ablation: Gradient2 latency-gradient limiter under DB slowdown | 9046 | 5375 (59.42%) | 571.90 / 2469.89 | 0 | 0 | [E3-gradient2](results/E3-gradient2/report.md) |
| **E4** | FIFO fairness, zero order inversions, and ETA accuracy (`always` mode) | 10153 | 10153 (100.00%) | 8.99 / 421.63 | 0 | 0 | [E4](results/E4/report.md) |
| **E4-prequeue** | Pre-queue random lottery vs FCFS post-open fairness | 6000 | 6000 (100.00%) | 8.27 / 932.86 | 0 | 2319027 | [E4-prequeue](results/E4-prequeue/report.md) |
| **E5** | Abuse resistance, PoW cost curve, and token security verification | 10 | 10 (100.00%) | 0.00 / 0.00 | 0 | 0 | [E5](results/E5/report.md) |
| **E6** | Chaos under load: leader kill, Redis outage + recovery, and upstream restart | 9752 | 9750 (99.98%) | 8.15 / 890.88 | 0 | 0 | [E6](results/E6/report.md) |

---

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
