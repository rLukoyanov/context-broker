# Real-agent pilot — baseline vs Context Broker

Generated: 2026-12-26T19:12:44.158Z
Run ID: `20261226190525-n4qf`
Seed: `1`
Agent: Claude Code CLI, model: `opencode-go/deepseek-v4.1-flash`
Workload: 4 modules × 4 tasks = 16 tasks, 2 agents/workers, shared repository, hidden verifier.
Order: arms interleaved step by step; both start from an empty manifest/context.

## Summary

| Metric | Baseline (no broker) | Context Broker |
|---|---:|---:|
| Verified tasks | 16 / 16 | 16 / 16 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 16 | 16 |
| Total cost (CLI-reported) | $5.5614 | $4.8626 |
| CVT (cost per verified task) | $0.3476 | $0.3039 |
| CVT change | — | −12.6% cheaper |
| Input tokens (uncached) | 62,843 | 48,204 |
| Cache read tokens | 1,337,344 | 1,186,688 |
| Cache write tokens | 0 | 0 |
| Output tokens | 12,710 | 11,483 |
| Model turns | 78 | 65 |
| Claude duration | 244.8s | 168.9s |

## Attempts

| Arm | Task | Worker | Attempt | OK | Cost | Turns | In / cache-read / out | Context delta | Verifier |
|---|---|---:|---:|---|---:|---:|---|---|---|
| baseline | m0_a | 0 | 1 | yes | $0.1136 | 5 | 15351 / 46592 / 540 | n/a | passed |
| baseline | m1_a | 1 | 1 | yes | $0.1135 | 5 | 15310 / 46592 / 545 | n/a | passed |
| baseline | m2_a | 0 | 1 | yes | $0.1670 | 5 | 1437 / 65280 / 543 | n/a | passed |
| baseline | m3_a | 1 | 1 | yes | $0.1645 | 4 | 1430 / 64512 / 464 | n/a | passed |
| baseline | m1_b | 0 | 1 | yes | $0.2259 | 5 | 1575 / 70144 / 639 | n/a | passed |
| baseline | m3_b | 1 | 1 | yes | $0.2226 | 4 | 1892 / 68096 / 583 | n/a | passed |
| baseline | m0_b | 0 | 1 | yes | $0.2901 | 5 | 2159 / 75008 / 639 | n/a | passed |
| baseline | m2_b | 1 | 1 | yes | $0.2806 | 4 | 1784 / 72448 / 516 | n/a | passed |
| baseline | m2_c | 0 | 1 | yes | $0.3550 | 5 | 1732 / 81152 / 623 | n/a | passed |
| baseline | m0_c | 1 | 1 | yes | $0.3606 | 5 | 2161 / 97024 / 827 | n/a | passed |
| baseline | m3_c | 0 | 1 | yes | $0.4220 | 5 | 1666 / 86784 / 613 | n/a | passed |
| baseline | m1_c | 1 | 1 | yes | $0.4229 | 4 | 1509 / 83200 / 527 | n/a | passed |
| baseline | m3_d | 0 | 1 | yes | $0.5726 | 7 | 4542 / 142336 / 2270 | n/a | passed |
| baseline | m2_d | 1 | 1 | yes | $0.5501 | 6 | 3172 / 135168 / 1748 | n/a | passed |
| baseline | m1_d | 0 | 1 | yes | $0.6692 | 5 | 4963 / 104192 / 785 | n/a | passed |
| baseline | m0_d | 1 | 1 | yes | $0.6315 | 4 | 2160 / 98816 / 848 | n/a | passed |
| broker | m0_a | 0 | 1 | yes | $0.1137 | 5 | 15381 / 46592 / 538 | have:[]; read:[src/m0.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m1_a | 1 | 1 | yes | $0.1174 | 5 | 14841 / 47360 / 782 | have:[]; read:[src/m1.js@v1,src/common.js@v1]; refresh:[] | passed |
| broker | m0_b | 0 | 1 | yes | $0.1531 | 3 | 925 / 48384 / 424 | have:[src/m0.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_b | 1 | 1 | yes | $0.1551 | 3 | 609 / 49408 / 398 | have:[src/m1.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_a | 0 | 1 | yes | $0.2035 | 4 | 1073 / 68096 / 440 | have:[src/common.js@v1]; read:[src/m2.js@v1]; refresh:[] | passed |
| broker | m3_a | 1 | 1 | yes | $0.2046 | 4 | 718 / 69376 / 447 | have:[src/common.js@v1]; read:[src/m3.js@v1]; refresh:[] | passed |
| broker | m2_b | 0 | 1 | yes | $0.2471 | 3 | 1415 / 52992 / 403 | have:[src/m2.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_b | 1 | 1 | yes | $0.2570 | 4 | 689 / 73344 / 492 | have:[src/m3.js@v2,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_c | 0 | 1 | yes | $0.2953 | 3 | 1339 / 55808 / 544 | have:[src/m2.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_c | 1 | 1 | yes | $0.3133 | 4 | 969 / 77440 / 508 | have:[src/m3.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_c | 0 | 1 | yes | $0.3426 | 3 | 1275 / 58624 / 462 | have:[src/m0.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_c | 1 | 1 | yes | $0.3713 | 4 | 865 / 82048 / 508 | have:[src/m1.js@v3,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m2_d | 0 | 1 | yes | $0.4700 | 6 | 3669 / 127744 / 1810 | have:[src/m2.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m3_d | 1 | 1 | yes | $0.4972 | 6 | 1269 / 135168 / 2078 | have:[src/m3.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m0_d | 0 | 1 | yes | $0.5508 | 4 | 2249 / 94720 / 887 | have:[src/m0.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |
| broker | m1_d | 1 | 1 | yes | $0.5706 | 4 | 918 / 99584 / 762 | have:[src/m1.js@v4,src/common.js@v1]; read:[]; refresh:[] | passed |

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

Run workspace (repo copies and sessions): `/var/folders/1d/574r2nyj1zl682hh22s81y440000gn/T/cb-real-pilot-yueO99`
