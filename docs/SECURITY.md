# Turnstile Security Model

Turnstile is a security-sensitive edge reverse proxy and virtual waiting room. This document covers its threat model, cryptographic controls, rate limiting, header/cookie hygiene, and non-goals.

## 1. Threat Model

Turnstile protects a downstream web application during extreme traffic spikes and adversarial abuse from:

- **Queue jumping & token forgery:** Forging or replaying queue tickets (`ts_ticket`), active passes (`ts_pass`), or proof-of-work nonces (`nc`).
- **Session sharing / ticket scalping:** Sharing an admitted `seq` link or copying a ticket across browsers/devices to mint multiple upstream sessions.
- **Bot-farm queue flooding:** Rapid `/__turnstile/join` floods from a single IP, IPv6 subnet, or rotating headless script pool.
- **Upstream probing & header spoofing:** Injecting `X-Turnstile-*` headers, leaking Turnstile HMAC cookies into upstream logs/apps, or spoofing `X-Forwarded-For`.
- **Open redirects & XSS:** Trick return URLs (`//evil.com`, `/\evil.com`, control characters) or inline script injection on the waiting-room page.
- **Unauthenticated operator control:** Unauthorized mode switches, resets, or rate changes via the admin API.

## 2. Cryptographic Binding & Key Rotation

Every Turnstile token uses the compact `v1.<base64url-payload>.<base64url-hmac-sha256>` wire format verified before trusting any claim:

- **Device binding (`ts_did`):** A 128-bit random opaque cookie stored `HttpOnly`, `SameSite=Lax`. Every signed ticket (`tk`), pass (`ps`), and PoW challenge nonce (`nc`) embeds `d = SHA-256(ts_did)[:16]` (base64url). Presenting a valid ticket or pass without the matching `ts_did` fails verification (`device_mismatch`).
- **Pass session uniqueness (`sid`):** On redemption, Turnstile computes deterministic `sid = HMAC-SHA256(key, event + ":" + seq + ":" + did_hash)[:16]`. Redis Lua `redeem.lua` atomically executes `SET redeemed:<seq> <sid> NX EX <ttl>`, permitting same-device retries (`cur == sid`) while returning `409 ticket_used` to any distinct device.
- **Key rotation (`TURNSTILE_KEYS`):** Accepts comma-separated `<kid>:<base64-secret>` entries (>= 32 bytes each). Nodes sign with the primary (first) key and verify against any listed key ID `k`, allowing zero-downtime secret rotation.
- **Clock skew (`D11`):** Multi-node timestamp checks allow ±30 seconds clock skew tolerance across replicas.

## 3. Adaptive Proof-of-Work & Trade-offs

When `pow.enabled` is true, `GET /__turnstile/challenge` mints a short-lived signed nonce `nc` (2-minute expiry) bound to `did_hash` and current difficulty `bits`:

```text
bits = clamp(base_bits + max(0, floor(log2(join_rate / baseline_join_rate))), base_bits, max_bits)
```

Browsers solve `SHA-256(r + ":" + solution)` off the UI thread in a Web Worker (`pow-worker.js` + pure-JS FIPS 180-4 `sha256.js`, verified against Go `crypto/sha256` across 1,000 test vectors). Each challenge nonce `r` is marked single-use in Redis (`SET nonce:<r> 1 NX EX 180`) inside `POST /__turnstile/join` so solving one puzzle cannot be replayed.

### Measured PoW Cost Curve (`E5`, `crowd abuse`)

| Difficulty (bits) | Mean Solve (ms) | Hash Throughput | Single-Core Bot Join Ceiling |
|---|---|---|---|
| 16 | 8.66 ms | ~7.00 MH/s | 115.4 joins/s |
| 18 | 42.41 ms | ~6.96 MH/s | 23.6 joins/s |
| 20 | 115.38 ms | ~6.91 MH/s | 8.7 joins/s |
| 22 | 193.17 ms | ~6.94 MH/s | 5.2 joins/s |

Increasing `max_bits` trades linear client wait (~0.1–0.6s in JS Web Workers) for exponential bot CPU amplification. Notice PoW raises attacker compute cost without requiring third-party CAPTCHAs, though well-funded GPU/SIMD farms can still compute SHA-256 faster than browser JS.

## 4. Rate Limiting & Trusted-Proxy Extraction

- **Right-to-left XFF walk (`internal/clientip`):** `X-Forwarded-For` is consulted *only* when the TCP peer (`RemoteAddr`) is inside `trusted_proxies` CIDRs. The rightmost untrusted IP becomes the client IP; untrusted peers cannot spoof XFF.
- **IPv6 `/64` bucketing:** IPv6 addresses mask to `/64` (`net.CIDRMask(64, 128)`) so single-host SLAAC/rotation across a `/64` shares one quota.
- **Redis Lua GCRA (`lua/gcra.lua`):** Enforces per-key `join_per_minute` and `join_burst` cleanly without fixed-window boundary bursts.

## 5. Proxy & Web Surface Hardening

- **Header/cookie hygiene:** Outbound requests strip `ts_*` cookies and `X-Turnstile-*` headers; upstream responses strip `X-Turnstile-*`.
- **Waiting-room CSP & headers:** `200 OK` with `Cache-Control: no-store`, `X-Frame-Options: DENY`, `X-Content-Type-Options: nosniff`, and `Content-Security-Policy: default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'`.
- **Open-redirect sanitization (`ValidateReturnPath`):** Only `GET`/`HEAD` requests save `ts_ret`; return paths must start with `/`, must not begin with `//` or `/\`, must reject `\`, control characters (`< 0x20` or `0x7f`), and must be `<= 512` bytes.
- **Admin authentication:** All `/admin/*` endpoints on `:9091` enforce constant-time Bearer token comparison (`crypto/subtle.ConstantTimeCompare`) when `TURNSTILE_ADMIN_TOKEN` is configured; `POST /admin/reset` is disabled unless `TURNSTILE_ALLOW_RESET=1`.

## 6. Fuzz Testing

Native Go fuzz targets cover every untrusted parser and sanitizer (`task fuzz` runs 30s each):

- `FuzzVerifyTokens` (`internal/token`) — wire token decoding, base64, JSON, HMAC, claims bounds
- `FuzzValidateReturnPath` (`internal/room`) — open-redirect path sanitization invariants
- `FuzzJoinJSONBody` (`internal/room`) — `/__turnstile/join` HTTP JSON decoding & PoW handler
- `FuzzExtractorKey` (`internal/clientip`) — XFF chain parsing & IPv4/IPv6 key normalization

## 7. Explicit Non-Goals

- **TLS termination:** Production deployments should place TLS termination (HAProxy, Nginx, Envoy, or cloud ALB) in front of Turnstile and set `cookies.secure: true` plus accurate `trusted_proxies`.
- **Hardware attestation:** Turnstile uses self-contained HMAC tokens, GCRA rate limits, and SHA-256 PoW without external CAPTCHA or proprietary device-attestation APIs.
