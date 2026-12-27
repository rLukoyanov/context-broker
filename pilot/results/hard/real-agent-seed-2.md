# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T19:18:55.411Z
Run ID: `20261226191253-vls4`
Seed: `2`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 4 tasks = 16 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 16 / 16 | 16 / 16 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 16 | 16 |
| Total cost (CLI-reported) | $5.2649 | $4.6291 |
| CVT (cost per verified task) | $0.3291 | $0.2893 |
| CVT change | — | −12.1% cheaper |
| Input tokens (uncached) | 56,668 | 51,987 |
| Cache read tokens | 1,279,488 | 1,032,448 |
| Cache write tokens | 0 | 0 |
| Output tokens | 11,212 | 10,575 |
| Model turns | 70 | 59 |
| Claude duration | 192.1s | 145.6s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m3_a | 0 | 1 | yes | $0.1127 | 5 | 15114 / 46848 / 547 | n/a | passed |
| baseline | m2_a | 1 | 1 | yes | $0.1139 | 5 | 15351 / 46592 / 553 | n/a | passed |
| baseline | m1_a | 0 | 1 | yes | $0.1636 | 4 | 1446 / 64512 / 457 | n/a | passed |
| baseline | m0_a | 1 | 1 | yes | $0.1646 | 4 | 1258 / 64768 / 481 | n/a | passed |
| baseline | m2_b | 0 | 1 | yes | $0.2168 | 4 | 1443 / 68352 / 473 | n/a | passed |
| baseline | m0_b | 1 | 1 | yes | $0.2214 | 4 | 1917 / 68096 / 526 | n/a | passed |
| baseline | m3_b | 0 | 1 | yes | $0.2720 | 4 | 1457 / 72192 / 473 | n/a | passed |
| baseline | m1_b | 1 | 1 | yes | $0.2804 | 4 | 1955 / 72192 / 525 | n/a | passed |
| baseline | m3_c | 0 | 1 | yes | $0.3304 | 4 | 1559 / 76288 / 500 | n/a | passed |
| baseline | m0_c | 1 | 1 | yes | $0.3398 | 4 | 1561 / 77056 / 525 | n/a | passed |
| baseline | m1_c | 0 | 1 | yes | $0.3886 | 4 | 1023 / 81152 / 500 | n/a | passed |
| baseline | m2_c | 1 | 1 | yes | $0.4025 | 4 | 1745 / 81408 / 531 | n/a | passed |
| baseline | m0_d | 0 | 1 | yes | $0.5278 | 6 | 3862 / 131328 / 2169 | n/a | passed |
| baseline | m2_d | 1 | 1 | yes | $0.5271 | 6 | 3487 / 132608 / 1634 | n/a | passed |
| baseline | m1_d | 0 | 1 | yes | $0.6010 | 4 | 1546 / 98560 / 646 | n/a | passed |
| baseline | m3_d | 1 | 1 | yes | $0.6024 | 4 | 1944 / 97536 / 672 | n/a | passed |
| broker | m3_a | 0 | 1 | yes | $0.1109 | 5 | 15068 / 46848 / 485 | have:[]; read:[src/m3.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m2_a | 1 | 1 | yes | $0.1136 | 5 | 15356 / 46592 / 541 | have:[]; read:[src/m2.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m3_b | 0 | 1 | yes | $0.1505 | 3 | 1202 / 47872 / 386 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_b | 1 | 1 | yes | $0.1528 | 3 | 899 / 48384 / 419 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_c | 0 | 1 | yes | $0.1926 | 3 | 1165 / 50432 / 443 | have:[src/m3.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_a | 1 | 1 | yes | $0.2036 | 4 | 1055 / 68096 / 460 | have:[src/common.js@v1]; read:[src/m1.js@v1]; refresh:[] | passed |
| broker | m0_a | 0 | 1 | yes | $0.2433 | 4 | 1045 / 71168 / 397 | have:[src/common.js@v1]; read:[src/m0.js@v1]; refresh:[] | passed |
| broker | m1_b | 1 | 1 | yes | $0.2475 | 3 | 1465 / 52992 / 402 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_b | 0 | 1 | yes | $0.2852 | 3 | 988 / 55552 / 366 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_c | 1 | 1 | yes | $0.2938 | 3 | 1265 / 55808 / 486 | have:[src/m1.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_c | 0 | 1 | yes | $0.3291 | 3 | 1068 / 57856 / 386 | have:[src/m0.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_c | 1 | 1 | yes | $0.3401 | 3 | 1315 / 58368 / 419 | have:[src/m2.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_d | 0 | 1 | yes | $0.4584 | 6 | 3148 / 126720 / 2007 | have:[src/m0.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_d | 1 | 1 | yes | $0.4673 | 5 | 3739 / 105472 / 2230 | have:[src/m2.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_d | 0 | 1 | yes | $0.5140 | 3 | 1408 / 69632 / 548 | have:[src/m3.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_d | 1 | 1 | yes | $0.5266 | 3 | 1801 / 70656 / 600 | have:[src/m1.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |

## Setup & limitations

- Benchmark repo: `src/common.js` (`normalizeName`, `nameTokens`, `titleCase`) + 4 module files (`src/m0.js`..`src/m3.js`), 4 tasks per module (`greet` → `farewell` → `initials` → `formatProfile`).
- Verification is external: hidden Node asserts run after each attempt; out-of-scope edits are rejected and rolled back.
- Baseline: plain priority queue with the same dependencies, workers, prompts (task + relevant files), and verifier; agents keep session memory.
- Broker: harness calls Context Broker `next_task` / `complete_task` / `fail_task`; agent receives the same task details plus a compact `context_delta` hint (`already available`, `must read`, `must refresh`). The harness uploads an accurate per-session manifest snapshot before each `next_task`.
- The agent does not call MCP tools directly in this pilot; MCP transport is covered by integration tests/smoke.
- This is a single small run (8 tasks/arm, one model); it is a sanity pilot, not a statistically powered benchmark. CLI-reported `total_cost_usd` is used as money cost.

## Reproducibility

```bash
npm run db:up
CB_PILOT_CONFIRM=1 npm run pilot:real
```

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-XbvUz7`
