# Turnstile Operations Runbook

## Deployment & Configuration

Turnstile loads configuration from a YAML file (`--config` or `TURNSTILE_CONFIG`) layered with `TURNSTILE_*` environment overrides (uppercase YAML paths joined with `_`, e.g., `TURNSTILE_GATE_ALGORITHM=gradient2`, `TURNSTILE_ROOM_RATE_MAX=1000`).

### Required Secrets
- `TURNSTILE_KEYS`: Comma-separated `<kid>:<base64-secret>` HMAC-SHA256 signing keys (>= 32 decoded bytes). The first key signs new tokens; all listed keys remain valid for verification during rotation.
- `TURNSTILE_ADMIN_TOKEN`: Optional Bearer token protecting all `/admin/*` endpoints on `admin_listen` (`:9091`).

### Production Recommendations
1. Terminate TLS at the edge load balancer (HAProxy/Envoy/ALB), set `cookies.secure: true`, and list your proxy CIDRs under `trusted_proxies` so `internal/clientip` extracts real client IPs accurately.
2. Run at least 2–3 Turnstile replicas behind a round-robin LB, sharing one Redis instance or Redis Cluster (all multi-key operations share hash tag `{<event_id>}`).
3. Leave `TURNSTILE_ALLOW_RESET` unset (`false`) in production so `/admin/reset` stays disabled.

## Local Stack Commands (`Taskfile.yml`)

| Command | Purpose |
|---|---|
| `task check` | Format check, `go vet`, `golangci-lint`, and all unit tests |
| `task test:race` | Run Go race detector (`-race ./...`) inside `golang:1.27.4` Docker |
| `task test:integration` | Run Postgres (`gradebook`), Redis (`queue`), and HTTP multi-node (`proxy`) integration tests |
| `task fuzz` | Run all 4 fuzz targets for 30s each |
| `task up` / `task down` | Start / stop full Compose stack (`redis`, `postgres`, `gradebook`, `turnstile`, `haproxy`, `prometheus`) |
| `task seed` | Populate PostgreSQL with 50,000 students, 48 courses, and 2.4M marks |
| `task smoke` | Quick end-to-end waiting-room benchmark verification |
| `task grafana` | Launch Prometheus + Grafana (`http://localhost:3000`, `turnstile-main` dashboard) |
| `task bench -- <name>` | Run an individual experiment YAML from `experiments/` |
| `task bench:all` | Run all E0–E6 experiments sequentially |
| `task report:final` | Promote latest valid unscaled runs to `results/` + `headline.png` |

## Operator Controls (`:9091`)

All admin calls authenticate with `Authorization: Bearer $TURNSTILE_ADMIN_TOKEN` when configured:

```bash
# Inspect live cluster + node state
curl -H "Authorization: Bearer $TOKEN" http://localhost:9091/admin/state

# Switch cluster operating mode: off | limiter | auto | always
curl -X POST -H "Authorization: Bearer $TOKEN" -d '{"mode":"always"}' http://localhost:9091/admin/mode

# Freeze admission (hold waiting queue at current served_upto)
curl -X POST -H "Authorization: Bearer $TOKEN" http://localhost:9091/admin/pause

# Resume admission
curl -X POST -H "Authorization: Bearer $TOKEN" http://localhost:9091/admin/resume

# Update min/max admission rate bounds (users/s)
curl -X POST -H "Authorization: Bearer $TOKEN" -d '{"min":20,"max":400}' http://localhost:9091/admin/rate
```

A built-in live operator console with sparklines is also served at `GET /admin/ui`.

## Failure Playbook

- **Redis outage mid-event:**
  - *Symptom:* `turnstile_store_errors_total` increments; `turnstile_state_refresh_age_seconds` grows; waiting visitors see "Queue temporarily busy; retrying..." (`503 unavailable`).
  - *Behavior:* Existing pass holders continue browsing normally via local HMAC validation; Gate concurrency limits still protect Gradebook.
  - *Recovery:* Restore Redis connectivity; Turnstile nodes automatically resume leadership and state refresh within 1–3 seconds without clearing existing passes.
- **Leader node crash:**
  - *Behavior:* Standby replicas acquire the 3-second Redis lease with `epoch + 1`, resetting local smoothing history from persisted state. Fenced Lua scripts guarantee zero stale writes.
- **Key rotation:**
  1. Deploy Turnstile with `TURNSTILE_KEYS="k2:<new>,k1:<old>"`.
  2. Wait longer than `max(ticket_ttl, pass_ttl)` (default 6h).
  3. Remove `k1` from `TURNSTILE_KEYS` on the next rolling restart.
