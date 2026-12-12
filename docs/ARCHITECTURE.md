# Turnstile Architecture

Turnstile is a horizontally scalable HTTP reverse proxy and virtual waiting room built in Go. It sits in front of an origin application (demonstrated here with **Gradebook**, a deliberately fragile student results portal backed by PostgreSQL) behind a stateless round-robin L7 load balancer (**HAProxy**), using **Redis** as the shared cluster coordinator.

## System Topology

```text
crowd (open-model generator)
        │
        ▼ HTTP :8080 (X-Forwarded-For)
   ┌─────────┐
   │ HAProxy │  (round-robin across Turnstile nodes; :8001 direct baseline)
   └────┬────┘
        │
  ┌─────┼──────────┐
  ▼     ▼          ▼
ts-1   ts-2       ts-3       (stateless Turnstile proxies + waiting room + controller)
  │     │          │
  ├─────┴──────────┼───────────► Redis (Lua atomics, GCRA, HLL, lease election)
  │                │
  └────────┬───────┘
           ▼ HTTP :8081
      Gradebook (:8081 app, :9082 chaos/metrics)
           │
           ▼ SQL
      PostgreSQL 17 (50k students, 48 courses, 2.4M marks)
```

## Components

### 1. Edge Proxy (`internal/proxy`, `internal/gate`)
- Every incoming request passes through header/cookie hygiene (`ts_*` cookies and `X-Turnstile-*` headers stripped before forwarding upstream; `X-Turnstile-*` stripped from upstream responses).
- Requests enter an instance-local adaptive concurrency `Gate` backed by either `Fixed`, `AIMD`, or `Gradient2` limiters (`internal/gate`).
- A custom `http.RoundTripper` measures upstream time-to-headers RTT and feeds both a sliding 1-second 10×100ms bucket `RTTHistogram` (for O(1) cluster p95 reporting) and `Gradient2` short/long RTT EWMA tracking.
- Overload requests waiting beyond `queue_timeout` are shed cleanly (`503 Service Unavailable` HTML or JSON + `Retry-After`).

### 2. Virtual Waiting Room (`internal/room`, `internal/token`, `internal/pow`, `internal/clientip`)
- In `auto` mode, Turnstile passes traffic directly to Gradebook while issuing sliding HMAC-SHA256 passes (`ts_pass`) after gate admission. When cluster shed ratio or p95 latency breaches configured thresholds for consecutive controller ticks, the leader activates the waiting room.
- Arrivals without a valid `ts_pass` receive a self-contained, CSP-locked waiting-room page (`< 30 KiB`, zero inline scripts/styles) or `429 waiting_room_required` JSON.
- Browsers fetch `/__turnstile/challenge`, solve an optional adaptive SHA-256 Proof-of-Work challenge inside a Web Worker (`pow-worker.js` + pure-JS `sha256.js`), and call `POST /__turnstile/join`.
- `internal/clientip` resolves the real client IP via right-to-left `X-Forwarded-For` traversal anchored on `trusted_proxies`, masking IPv6 to `/64` for per-client GCRA rate limiting.

### 3. Shared Redis State & Fenced Leadership (`internal/queue`, `internal/controller`)
- **Single-key-slot atomicity:** All keys for an event share hash tag `ts:{<event_id>}:*`, keeping multi-key Lua scripts Cluster-compatible.
- **Idempotent queue joins (`lua/join.lua`):** Each device fingerprint `did_hash = SHA-256(ts_did)[:16]` maps to at most one sequence number `seq` across browser tabs. When `room.opens_at` is set in the future, arrivals join the `prequeue` set (`seq = 0`) until the opening lottery assigns shuffled sequences.
- **Epoch-fenced leader election (`lua/acquire_leader.lua`, `renew_leader.lua`, `advance.lua`, `write_control.lua`):** Only the node holding the active `node|epoch` lease may advance `served_upto` or write cluster control fields. Split-brain or stale leaders are rejected with `ErrNotLeader`.
- **Degraded operation:** Pass verification is local HMAC-SHA256 (`v1.<payload>.<sig>`) requiring zero Redis calls per request. If Redis fails mid-event, existing pass holders continue browsing uninterrupted while the Gate protects Gradebook from overload; waiting visitors receive `503 unavailable` with exponential backoff until Redis recovers.

### 4. Demo Origin & Observability (`internal/gradebook`, `internal/admin`, `deploy/prometheus`, `deploy/grafana`)
- **Gradebook** models realistic overload pathologies: finite worker pool (`GB_WORKERS=200`), Postgres pool (`GB_DB_POOL=30`), `bcrypt` logins, unindexed session lookups, and live window-function class rankings.
- Each Turnstile node exposes `/healthz`, `/readyz`, `/metrics` (24 `turnstile_*` Prometheus metrics), and Bearer-authenticated `/admin/*` endpoints + `/admin/ui` sparklines on `:9091`.
