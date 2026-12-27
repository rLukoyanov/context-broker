# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T18:32:36.714Z
Run ID: `20261226182951-jxix`
Seed: `3`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 2 tasks = 8 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 8 / 8 | 8 / 8 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 8 | 8 |
| Total cost (CLI-reported) | $1.7531 | $1.5568 |
| CVT (cost per verified task) | $0.2191 | $0.1946 |
| CVT change | — | −11.2% cheaper |
| Input tokens (uncached) | 55,028 | 39,885 |
| Cache read tokens | 483,840 | 499,968 |
| Cache write tokens | 0 | 0 |
| Output tokens | 4,220 | 4,261 |
| Model turns | 37 | 34 |
| Claude duration | 80.6s | 73.0s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m1_a | 0 | 1 | yes | $0.1116 | 5 | 14891 / 46592 / 555 | n/a | passed |
| baseline | m0_a | 1 | 1 | yes | $0.1133 | 5 | 15374 / 46080 / 537 | n/a | passed |
| baseline | m2_a | 0 | 1 | yes | $0.2320 | 4 | 16850 / 48384 / 476 | n/a | passed |
| baseline | m3_a | 1 | 1 | yes | $0.1658 | 5 | 1487 / 64000 / 520 | n/a | passed |
| baseline | m3_b | 0 | 1 | yes | $0.2863 | 4 | 1627 / 67328 / 502 | n/a | passed |
| baseline | m1_b | 1 | 1 | yes | $0.2215 | 5 | 1518 / 68096 / 564 | n/a | passed |
| baseline | m0_b | 0 | 1 | yes | $0.3423 | 4 | 1575 / 71168 / 502 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.2802 | 5 | 1706 / 72192 / 564 | n/a | passed |
| broker | m1_a | 0 | 1 | yes | $0.1125 | 5 | 15175 / 46336 / 540 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m0_a | 1 | 1 | yes | $0.1146 | 5 | 15458 / 46080 / 570 | have:[]; read:[src/m0.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_b | 0 | 1 | yes | $0.1664 | 4 | 1580 / 64000 / 559 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_a | 1 | 1 | yes | $0.1657 | 4 | 1435 / 64000 / 479 | have:[src/common.js@v1]; read:[src/m2.js@v1]; refresh:[] | passed |
| broker | m3_a | 0 | 1 | yes | $0.2191 | 4 | 1469 / 67840 / 455 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m0_b | 1 | 1 | yes | $0.2225 | 4 | 1466 / 68096 / 617 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 0 | 1 | yes | $0.2749 | 4 | 1575 / 71424 / 490 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_b | 1 | 1 | yes | $0.2810 | 4 | 1727 / 72192 / 551 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-nJG5JN`
