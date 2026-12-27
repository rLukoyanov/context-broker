# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T17:50:29.308Z
Run ID: `20261226174712-0geh`
Seed: `1`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 2 tasks = 8 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 8 / 8 | 8 / 8 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 8 | 8 |
| Total cost (CLI-reported) | $1.6197 | $1.3072 |
| CVT (cost per verified task) | $0.2025 | $0.1634 |
| CVT change | — | −19.3% cheaper |
| Input tokens (uncached) | 57,115 | 29,666 |
| Cache read tokens | 480,256 | 436,480 |
| Cache write tokens | 0 | 0 |
| Output tokens | 4,122 | 3,789 |
| Model turns | 34 | 30 |
| Claude duration | 95.3s | 88.8s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m0_a | 0 | 1 | yes | $0.1144 | 5 | 15413 / 46080 / 570 | n/a | passed |
| baseline | m1_a | 1 | 1 | yes | $0.1133 | 5 | 15196 / 46336 / 566 | n/a | passed |
| baseline | m2_a | 0 | 1 | yes | $0.1647 | 4 | 1298 / 64000 / 475 | n/a | passed |
| baseline | m3_a | 1 | 1 | yes | $0.1633 | 4 | 1248 / 64000 / 469 | n/a | passed |
| baseline | m1_b | 0 | 1 | yes | $0.2181 | 4 | 1433 / 67584 / 497 | n/a | passed |
| baseline | m3_b | 1 | 1 | yes | $0.2172 | 4 | 1409 / 67584 / 524 | n/a | passed |
| baseline | m0_b | 0 | 1 | yes | $0.2743 | 4 | 1633 / 71168 / 497 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.3545 | 4 | 19485 / 53504 / 524 | n/a | passed |
| broker | m0_a | 0 | 1 | yes | $0.1152 | 5 | 15497 / 46080 / 586 | have:[]; read:[src/m0.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_a | 1 | 1 | yes | $0.0736 | 5 | 6486 / 55040 / 545 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m2_a | 0 | 1 | yes | $0.1670 | 4 | 1528 / 64000 / 487 | have:[src/common.js@v1]; read:[src/m2.js@v1]; refresh:[] | passed |
| broker | m1_b | 1 | 1 | yes | $0.1144 | 3 | 1258 / 47616 / 429 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_b | 0 | 1 | yes | $0.2091 | 3 | 1178 / 50688 / 437 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_a | 1 | 1 | yes | $0.1666 | 4 | 1451 / 67072 / 456 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m2_b | 0 | 1 | yes | $0.2524 | 3 | 1263 / 52992 / 418 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 1 | 1 | yes | $0.2089 | 3 | 1005 / 52992 / 431 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |

## Setup & limitations

- Benchmark repo: `src/common.js` + 4 module files (`src/m0.js`..`src/m3.js`), 2 tasks per module (`greet`, then `farewell`).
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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-8jRXF8`
