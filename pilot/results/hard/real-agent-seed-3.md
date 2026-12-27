# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T19:24:45.037Z
Run ID: `20261226191855-jwo3`
Seed: `3`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 4 tasks = 16 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 16 / 16 | 16 / 16 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 16 | 16 |
| Total cost (CLI-reported) | $5.2822 | $5.1528 |
| CVT (cost per verified task) | $0.3301 | $0.3221 |
| CVT change | — | −2.4% cheaper |
| Input tokens (uncached) | 57,115 | 68,896 |
| Cache read tokens | 1,294,336 | 1,036,032 |
| Cache write tokens | 0 | 0 |
| Output tokens | 11,091 | 10,771 |
| Model turns | 71 | 60 |
| Claude duration | 184.7s | 140.5s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m1_a | 0 | 1 | yes | $0.1122 | 5 | 15276 / 46592 / 501 | n/a | passed |
| baseline | m0_a | 1 | 1 | yes | $0.1136 | 5 | 15320 / 46592 / 550 | n/a | passed |
| baseline | m2_a | 0 | 1 | yes | $0.1631 | 4 | 1685 / 64000 / 417 | n/a | passed |
| baseline | m3_a | 1 | 1 | yes | $0.1647 | 4 | 1456 / 64512 / 460 | n/a | passed |
| baseline | m3_b | 0 | 1 | yes | $0.2150 | 4 | 1248 / 68096 / 467 | n/a | passed |
| baseline | m1_b | 1 | 1 | yes | $0.2196 | 4 | 1724 / 68096 / 490 | n/a | passed |
| baseline | m0_b | 0 | 1 | yes | $0.2700 | 4 | 1488 / 71680 / 467 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.2756 | 4 | 1560 / 72192 / 484 | n/a | passed |
| baseline | m3_c | 0 | 1 | yes | $0.3447 | 5 | 1745 / 95744 / 726 | n/a | passed |
| baseline | m1_c | 1 | 1 | yes | $0.3367 | 4 | 1778 / 76288 / 561 | n/a | passed |
| baseline | m0_c | 0 | 1 | yes | $0.4049 | 4 | 1485 / 81408 / 482 | n/a | passed |
| baseline | m2_c | 1 | 1 | yes | $0.3973 | 4 | 1480 / 81152 / 507 | n/a | passed |
| baseline | m0_d | 0 | 1 | yes | $0.5290 | 6 | 3268 / 132096 / 1669 | n/a | passed |
| baseline | m3_d | 1 | 1 | yes | $0.5258 | 6 | 3409 / 131840 / 1823 | n/a | passed |
| baseline | m2_d | 0 | 1 | yes | $0.6045 | 4 | 2087 / 97024 / 663 | n/a | passed |
| baseline | m1_d | 1 | 1 | yes | $0.6055 | 4 | 2106 / 97024 / 824 | n/a | passed |
| broker | m1_a | 0 | 1 | yes | $0.1152 | 5 | 15677 / 46336 / 544 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m0_a | 1 | 1 | yes | $0.1104 | 5 | 15049 / 46848 / 471 | have:[]; read:[src/m0.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_b | 0 | 1 | yes | $0.1543 | 3 | 942 / 48384 / 411 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_b | 1 | 1 | yes | $0.1495 | 3 | 1330 / 47616 / 343 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_a | 0 | 1 | yes | $0.2816 | 4 | 18050 / 51200 / 455 | have:[src/common.js@v1]; read:[src/m2.js@v1]; refresh:[] | passed |
| broker | m3_a | 1 | 1 | yes | $0.2002 | 4 | 1389 / 67072 / 409 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m2_b | 0 | 1 | yes | $0.3227 | 3 | 797 / 53760 / 413 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 1 | 1 | yes | $0.2392 | 3 | 763 / 52992 / 348 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_c | 0 | 1 | yes | $0.3886 | 4 | 1544 / 75520 / 817 | have:[src/m1.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_c | 1 | 1 | yes | $0.2810 | 3 | 1027 / 55040 / 365 | have:[src/m3.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_c | 0 | 1 | yes | $0.4354 | 3 | 1190 / 59904 / 435 | have:[src/m2.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_c | 1 | 1 | yes | $0.3253 | 3 | 1346 / 57088 / 364 | have:[src/m0.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_d | 0 | 1 | yes | $0.5623 | 5 | 3432 / 108032 / 2226 | have:[src/m2.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_d | 1 | 1 | yes | $0.4553 | 6 | 2955 / 125184 / 2103 | have:[src/m0.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_d | 0 | 1 | yes | $0.6223 | 3 | 1975 / 71936 / 567 | have:[src/m1.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_d | 1 | 1 | yes | $0.5095 | 3 | 1430 / 69120 / 500 | have:[src/m3.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-t33tUB`
