# Store concurrency

## Model

| Piece | Rule |
|-------|------|
| Camera indexes | Immutable after `NewStore` |
| Entry | Own `RWMutex`; values replaced (pointer swap), not mutated in place |
| `FetchImages` | **Single-flight** — overlapping calls skip |
| Ready gate | `close(ready)` **once** via `sync.Once` — opened by the first cycle **or** the startup deadline |
| Readers | Never wait on the gate. `Get`, `SynopticStids`, `GetWeatherStation*` answer at once |
| Snapshots | `Get` / `ShallowSnapshot` are frozen handshakes |

## Dual ETag

| Field | Role |
|-------|------|
| `HTTPHeaders.ETag` | Upstream HEAD validator — skip GET when unchanged |
| `Image.ETag` | Content hash — served to clients / `If-None-Match` |

## Ready vs healthy

| Signal | Meaning |
|--------|---------|
| `IsReady()` | First fetch cycle finished (ok or all failed) |
| `Ready(ctx)` | Waits for the gate, bounded by the startup deadline and by `ctx` |
| `HasAnyLiveImage()` | ≥1 non-iframe camera with Status 200 + body |
| `LiveImageCount()` | live and total image cameras |
| `/healthcheck` | **Liveness only.** 200 unless the config has no cameras or a canyon page fails to render |
| `/_/ready` | Deep check. 503 unless the first cycle finished, ≥1 image is live, and all six pages render |

`/healthcheck` drives Fly proxy routing on one machine, so no condition in it
may depend on a camera origin. A dead origin must degrade the site to stale
images, never depool it. That conflation caused the 2026-10-14 outage.
`/_/ready` is polled by CI and alerts, never by the proxy.

The gate opening is not a readiness claim. `DeadlineHonest` in
`web/tla/StoreGate.tla` pins the split: the gate may open on the deadline, and
`IsReady()` stays false until a cycle really finishes.

## TLA+

Specs under `web/tla/`.

- `StoreGate.tla` — the gate and the readers. `NoPermanentPark` is the
  invariant the outage broke. `StoreGateNoDeadline.cfg` must keep failing it.
- `StoreReady.tla` — frozen. Pins the historical `Load+Store` regression, so
  `StoreReadyBuggy.cfg` must keep failing `WgNonNeg`.
