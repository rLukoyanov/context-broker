# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T18:29:50.741Z
Run ID: `20261226182650-18k8`
Seed: `2`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 2 tasks = 8 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 8 / 8 | 8 / 8 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 8 | 8 |
| Total cost (CLI-reported) | $1.5151 | $1.5047 |
| CVT (cost per verified task) | $0.1894 | $0.1881 |
| CVT change | — | −0.7% cheaper |
| Input tokens (uncached) | 36,164 | 38,930 |
| Cache read tokens | 502,144 | 464,128 |
| Cache write tokens | 0 | 0 |
| Output tokens | 4,209 | 4,091 |
| Model turns | 35 | 32 |
| Claude duration | 94.4s | 73.2s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m3_a | 0 | 1 | yes | $0.1135 | 5 | 15370 / 46080 / 543 | n/a | passed |
| baseline | m2_a | 1 | 1 | yes | $0.1116 | 5 | 14483 / 47104 / 624 | n/a | passed |
| baseline | m1_a | 0 | 1 | yes | $0.1626 | 4 | 1123 / 64000 / 461 | n/a | passed |
| baseline | m0_a | 1 | 1 | yes | $0.1612 | 5 | 799 / 65024 / 524 | n/a | passed |
| baseline | m2_b | 0 | 1 | yes | $0.2175 | 4 | 1683 / 67072 / 516 | n/a | passed |
| baseline | m0_b | 1 | 1 | yes | $0.2117 | 4 | 612 / 68992 / 520 | n/a | passed |
| baseline | m3_b | 0 | 1 | yes | $0.2729 | 4 | 1395 / 71168 / 516 | n/a | passed |
| baseline | m1_b | 1 | 1 | yes | $0.2642 | 4 | 699 / 72704 / 505 | n/a | passed |
| broker | m3_a | 0 | 1 | yes | $0.1130 | 5 | 14966 / 46592 / 596 | have:[]; read:[src/m3.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m2_a | 1 | 1 | yes | $0.1140 | 5 | 15428 / 46080 / 554 | have:[]; read:[src/m2.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_a | 0 | 1 | yes | $0.1646 | 4 | 1501 / 64000 / 483 | have:[src/common.js@v1]; read:[src/m1.js@v1]; refresh:[] | passed |
| broker | m2_b | 1 | 1 | yes | $0.1546 | 3 | 1236 / 47616 / 422 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 0 | 1 | yes | $0.2231 | 4 | 1763 / 67840 / 629 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_a | 1 | 1 | yes | $0.2064 | 4 | 1392 / 67072 / 455 | have:[src/common.js@v1]; read:[src/m0.js@v1]; refresh:[] | passed |
| broker | m1_b | 0 | 1 | yes | $0.2808 | 4 | 1707 / 71936 / 529 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_b | 1 | 1 | yes | $0.2482 | 3 | 937 / 52992 / 423 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-DqIUdm`
