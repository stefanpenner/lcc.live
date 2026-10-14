# TLA+ models — store / fetch / UDOT

Adversarial specs for concurrent state in `web/store` + `web/udot`.

| Spec | What | TLC (tiny lids) |
|------|------|-----------------|
| `StoreReady` | product CAS ready gate | PASS |
| `StoreReadyBuggy` | bait: Load+Store + WaitGroup Done | **FAIL** `WgNonNeg` |
| `StoreGate` | ready gate **plus the readers that wait on it** | PASS, incl. `NoPermanentPark` |
| `StoreGateNoDeadline` | bait: no startup deadline, one fetch hangs | **FAIL** `NoPermanentPark` |
| `StoreGateRecover` | panic keeps `wg.Done()` (recover) | PASS, incl. `EventuallyReady` |
| `StoreGatePanicNoDone` | bait: panic skips `wg.Done()` | **FAIL** `EventuallyReady`, `NoPermanentPark` PASS |
| `ImageFetch` | per-entry HEAD→GET→Write, dual ETag, ready | PASS core; bait `ReadyImpliesImage` **FAIL** |
| `UdotSnapshot` | independent domain gens + torn canyon page | PASS weak; bait `CoherentPage` **FAIL** |
| `OverlayGesture` | grid↔fullscreen, pinch, swipe nav + swipe-close | PASS (tiny lids) |
| `OverlayGestureBait` | gallery swipe under `suppressNav` | **FAIL** `NavSafe` |
| `OverlayGestureBaitPinchNav` | pinch-out changes `idx` | **FAIL** `NavSafe` |
| `OverlayGestureBaitClose` | dismiss without `swipeCandidate` | **FAIL** `Safe` |

```bash
tlc StoreReady.tla -c StoreReady.cfg          # expect pass
tlc StoreReady.tla -c StoreReadyBuggy.cfg     # expect fail
tlc -c StoreGate.cfg StoreGate.tla                 # expect pass
tlc -c StoreGateNoDeadline.cfg StoreGate.tla       # expect fail: NoPermanentPark
tlc -c StoreGateRecover.cfg StoreGate.tla          # expect pass
tlc -c StoreGatePanicNoDone.cfg StoreGate.tla      # expect fail: EventuallyReady
tlc ImageFetch.tla -c ImageFetch.cfg
tlc ImageFetch.tla -c ImageFetchBait.cfg      # expect fail
tlc UdotSnapshot.tla -c UdotSnapshot.cfg
tlc UdotSnapshot.tla -c UdotSnapshotBait.cfg  # expect fail
tlc -c OverlayGesture.cfg OverlayGesture.tla                 # expect pass
tlc -c OverlayGestureBait.cfg OverlayGesture.tla             # expect fail
tlc -c OverlayGestureBaitPinchNav.cfg OverlayGesture.tla     # expect fail
tlc -c OverlayGestureBaitClose.cfg OverlayGesture.tla        # expect fail
```

Lids: `MaxCycles=2`, `MaxVersions=2`, `MaxGen=2`, Overlay `MaxCams=3` `MaxFingers=2` — product may run more cycles / more cams; policy is the same.

**Why `StoreGate` exists.** `StoreReady` models the same gate and did not catch the
outage of 2026-10-14, where a hung camera fetch parked every page handler. It has no
reader variable, no `PROPERTIES` stanza and no fairness, so "a reader waits forever"
was not a statement the model could make, let alone violate. `StoreGate` adds
`reader[r]` and the liveness stanza. Keep `StoreReady` and its two configs frozen —
that PASS/FAIL pair pins the older `Load+Store` regression.

The last two rows are one experiment with two arms, and the gap between them is the
whole argument for `recover()` in the per-camera goroutine: a panic that skips
`wg.Done()` still leaves every reader answerable (the deadline opens the gate), and it
can never make the store hold data. A deadline bounds the wait. Only `recover()`
keeps the fetch loop alive.

**Overlay reduce notes:** `zoomed`/`suppressNav`/`swipeCandidate` are BOOLs (not scale/timer); `pinching` sticky until `fingers=0` (matches product leftover finger); `CanSwipe` = gallery only, `CanSwipeClose` = dismiss (orthogonal; close allowed Zoomed + during suppress).

See also `web/docs/concurrency.md`.
