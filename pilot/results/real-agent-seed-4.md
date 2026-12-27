# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T18:35:37.864Z
Run ID: `20261226183237-rtbr`
Seed: `4`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 2 tasks = 8 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 8 / 8 | 8 / 8 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 8 | 8 |
| Total cost (CLI-reported) | $1.4200 | $1.4584 |
| CVT (cost per verified task) | $0.1775 | $0.1823 |
| CVT change | — | +2.7% more expensive |
| Input tokens (uncached) | 31,239 | 38,225 |
| Cache read tokens | 509,696 | 429,568 |
| Cache write tokens | 0 | 0 |
| Output tokens | 4,530 | 3,907 |
| Model turns | 37 | 30 |
| Claude duration | 104.5s | 64.6s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m0_a | 0 | 1 | yes | $0.1167 | 5 | 15694 / 45824 / 612 | n/a | passed |
| baseline | m1_a | 1 | 1 | yes | $0.0740 | 5 | 6465 / 55040 / 566 | n/a | passed |
| baseline | m2_a | 0 | 1 | yes | $0.1678 | 4 | 1365 / 64000 / 493 | n/a | passed |
| baseline | m3_a | 1 | 1 | yes | $0.1287 | 5 | 1739 / 64000 / 561 | n/a | passed |
| baseline | m1_b | 0 | 1 | yes | $0.2234 | 4 | 1534 / 67584 / 564 | n/a | passed |
| baseline | m0_b | 1 | 1 | yes | $0.1851 | 5 | 1495 / 68608 / 585 | n/a | passed |
| baseline | m3_b | 0 | 1 | yes | $0.2814 | 4 | 1638 / 71424 / 564 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.2429 | 5 | 1309 / 73216 / 585 | n/a | passed |
| broker | m0_a | 0 | 1 | yes | $0.1148 | 5 | 15077 / 46592 / 643 | have:[]; read:[src/m0.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_a | 1 | 1 | yes | $0.1140 | 5 | 15446 / 46080 / 549 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m0_b | 0 | 1 | yes | $0.1550 | 3 | 867 / 48384 / 470 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_b | 1 | 1 | yes | $0.1554 | 3 | 1322 / 47616 / 440 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_a | 0 | 1 | yes | $0.2071 | 4 | 1282 / 67840 / 469 | have:[src/common.js@v1]; read:[src/m2.js@v1]; refresh:[] | passed |
| broker | m3_a | 1 | 1 | yes | $0.2085 | 4 | 1594 / 67072 / 465 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m2_b | 0 | 1 | yes | $0.2522 | 3 | 1479 / 52992 / 447 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 1 | 1 | yes | $0.2514 | 3 | 1158 / 52992 / 424 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-xUtvM1`
