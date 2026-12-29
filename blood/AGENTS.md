# Engine CLI Blood port

## User-accepted issue: Go regex parity

`track batch find-replace` currently supports literal matching. Use Blood's native regex package for regex support. Do not add a Go runtime, bridge, or compatibility layer to reproduce Go's regex behavior.

On every Blood version upgrade, compile and run a probe against the upgraded native regex package. Verify that `^(.+) \(Live\)$` with replacement `$1` turns `Night Drive (Live)` into `Night Drive`. Recheck these accepted differences and record the actual results with the upgrade verification.

| Pattern | Blood 0.0.26 | Go |
| --- | --- | --- |
| 33 capture groups nested around `a` | Rejects | Accepts |
| `\Q(a)\E` | Rejects | Accepts |
| `a{1001}` | Accepts | Rejects |
