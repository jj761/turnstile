# Turnstile Algorithms

## 1. Adaptive Concurrency Limiting (`internal/gate`)

Turnstile provides three pluggable concurrency limiters implementing a common `Limiter` interface, guarded by a FIFO waiter `Gate` with strict single-release accounting and `queue_timeout` shedding.

### Fixed
Maintains a constant per-node `limit` (`gate.fixed.limit`). Fast baseline, but cannot react when downstream DB latency spikes (`E3-fixed`).

### AIMD
Increases `limit` by +1 on healthy completions when `inflight >= limit/2`, and shrinks `limit = max(min, floor(limit * backoff))` on dropped requests (`rtt > drop_rtt`, `502`/`503`/`504`, or network errors). Because AIMD waits for overt drops or timeouts, tail latency degrades sharply before backing off (`E3-aimd`).

### Gradient2 (Default)
Tracks both a fast RTT estimate (`rtt_short`, smoothed over the last ~20 samples) and a baseline EWMA (`rtt_long`, window `long_window = 600` samples) measured strictly to upstream response headers:

```text
gradient = clamp((rtt_long * tolerance) / rtt_short, 0.5, 1.0)
newLimit = limit * gradient + headroom
limit    = limit * (1 - smoothing) + newLimit * smoothing
```

When upstream DB latency rises, `rtt_short` climbs before connections time out, shrinking concurrency proactively (`E3-gradient2`).

### Sliding 1-Second RTT p95 Histogram
Each node maintains a ring of 10×100ms buckets covering logarithmic millisecond intervals. Any node or controller tick computes `P95Ms()` across the last 1,000ms without sorting or storing unbounded sample arrays.

## 2. Leader-Elected Admission Controller (`internal/controller`)

Each Turnstile node publishes `NodeStats` (`requests`, `sheds`, `drops`, `inflight_avg`, `limit`, `p95_ms`, `new_passes`, `joins`) to Redis every 1 second and reads cluster state every 250ms. Nodes contend for a 3-second Redis lease (`acquire_leader.lua`) carrying a monotonically increasing `epoch`.

### Auto Activation & Deactivation
- **Activate:** In `auto` mode, if cluster `shed_ratio > activate.shed_ratio` or `max_p95 > slo_p95` for `activate.ticks` consecutive ticks (default 2 ticks), the leader sets `room_active = 1` and seeds `admit_rate = max(rate.min, 0.5 * recent_new_passes_per_sec, rate.initial)`.
- **Deactivate:** When `waiting == 0`, cluster gate utilization `< deactivate.util_below`, and `shed_ratio == 0` for `deactivate.calm_seconds` (default 60s), the leader clears `room_active = 0`.

### Cooldown-Damped AIMD Admission Rate
Student sessions exhibit a 15–25s dwell time inside Gradebook between pass redemption and peak SQL work. Un-damped 1-second controller ticks would repeatedly multiply `admit_rate` upward before latency feedback arrives, and then compound `decrease_factor` (`0.85^k`) downward when draining:

- **Overloaded** (`shed_ratio > 0.005 || drop_ratio > 0.005 || max_p95 > slo_p95`): Multiply `admit_rate *= decrease_factor` (`0.85`) and enforce a **4-second cooldown** before the next cut or increase.
- **Headroom** (`!overloaded && util < 0.65 && max_p95 < 0.4 * slo_p95`): Increase by `max(increase_min, admit_rate * increase_pct/100)` with a **3-second increase cooldown**.

### Redeem-Ratio Compensation
Abandoned queue positions would under-utilize Gradebook if 1 sequence = 1 visitor blindly. The leader records `(unix_ms, served_upto)` checkpoints every second in Redis (`ckpt`), compares `redeems` against sequences released over a 60s window (`redeem_ratio = clamp(redeemed / released, 0.33, 1.0)`), and scales sequence advancement by `ceil(target_users / redeem_ratio)`.

## 3. Pre-Queue Fisher-Yates Lottery
When `room.opens_at` is set in the future:
1. All pre-open arrivals enter `prequeue` (`SADD` per `did_hash`) with ticket `seq = 0`.
2. At `now >= opens_at`, the leader marks `prequeue_phase = assigning` (fencing concurrent joins with `ErrAssigning`), loads all members, runs cryptographic Fisher-Yates (`crypto/rand`), writes `did:<h> -> 1..N` via `SET` pipelines, initializes `seq = N`, and sets `prequeue_phase = done`.
3. Crash recovery: if a leader fails mid-assignment (`assigning`), the next elected leader re-runs `AssignPrequeue` idempotently.

## 4. GCRA Rate Limiting (`lua/gcra.lua`)
Per-IP `/__turnstile/join` throttling uses Redis-backed Generic Cell Rate Algorithm tracking a single theoretical arrival time (`TAT`) key per IP bucket (`emission = 60s / join_per_minute`, `burst_offset = emission * join_burst`). This provides exact leaky-bucket smoothing with zero fixed-window boundary spikes.

## 5. Adaptive Proof-of-Work (`internal/pow`)
When enabled, challenge difficulty scales logarithmically with cluster join rate (`join_rate` EWMA):

```text
bits = clamp(base_bits + max(0, floor(log2(join_rate / baseline_join_rate))), base_bits, max_bits)
```

Clients find non-negative integer `solution` such that `SHA-256(r + ":" + solution)` starts with `bits` zero bits. Verification requires one SHA-256 hash and an atomic single-use nonce mark (`nonce:<r>`).
