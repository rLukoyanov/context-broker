# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T18:38:28.428Z
Run ID: `20261226183538-0k6e`
Seed: `5`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 2 tasks = 8 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 8 / 8 | 8 / 8 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 8 | 8 |
| Total cost (CLI-reported) | $1.7267 | $1.4789 |
| CVT (cost per verified task) | $0.2158 | $0.1849 |
| CVT change | — | −14.4% cheaper |
| Input tokens (uncached) | 56,400 | 38,543 |
| Cache read tokens | 486,912 | 427,776 |
| Cache write tokens | 0 | 0 |
| Output tokens | 4,639 | 4,016 |
| Model turns | 40 | 30 |
| Claude duration | 73.8s | 84.4s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m2_a | 0 | 1 | yes | $0.1143 | 5 | 15399 / 46080 / 572 | n/a | passed |
| baseline | m1_a | 1 | 1 | yes | $0.1129 | 5 | 15166 / 46336 / 556 | n/a | passed |
| baseline | m3_a | 0 | 1 | yes | $0.1687 | 5 | 1687 / 64000 / 559 | n/a | passed |
| baseline | m0_a | 1 | 1 | yes | $0.1660 | 5 | 1450 / 64256 / 548 | n/a | passed |
| baseline | m0_b | 0 | 1 | yes | $0.2278 | 5 | 1951 / 68096 / 611 | n/a | passed |
| baseline | m3_b | 1 | 1 | yes | $0.2955 | 5 | 17726 / 52224 / 591 | n/a | passed |
| baseline | m1_b | 0 | 1 | yes | $0.2867 | 5 | 1395 / 73216 / 611 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.3548 | 5 | 1626 / 72704 / 591 | n/a | passed |
| broker | m2_a | 0 | 1 | yes | $0.1142 | 5 | 15442 / 46080 / 559 | have:[]; read:[src/m2.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_a | 1 | 1 | yes | $0.1146 | 5 | 15465 / 46080 / 568 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m3_a | 0 | 1 | yes | $0.1643 | 4 | 1263 / 64000 / 471 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m1_b | 1 | 1 | yes | $0.1585 | 3 | 1671 / 47360 / 476 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 0 | 1 | yes | $0.2083 | 3 | 1183 / 50432 / 516 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_a | 1 | 1 | yes | $0.2120 | 4 | 1554 / 67328 / 481 | have:[src/common.js@v1]; read:[src/m0.js@v1]; refresh:[] | passed |
| broker | m2_b | 0 | 1 | yes | $0.2526 | 3 | 1126 / 52992 / 485 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_b | 1 | 1 | yes | $0.2544 | 3 | 839 / 53504 / 460 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-H7UPsg`
