# Real-agent pilot — aggregated results

Generated: 2026-12-26T19:25:52.577Z
Runs (seeds): 1, 2, 3  ·  model: `opencode-go/deepseek-v4.1-flash`  ·  tasks: 16 per arm per run, 2 agents.

![CVT chart](real-agent-chart.png)

## Per-seed table

| Seed | Verified (base / broker) | Pass (base / broker) | Attempts (base / broker) | Cost base | Cost broker | CVT base | CVT broker | Δ CVT | Uncached input (base → broker) | Cache read (base → broker) | Turns (base → broker) |
|---:|---|---|---|---:|---:|---:|---:|---:|---|---|---|
| 1 | 16 / 16 | 100% / 100% | 16 / 16 | $5.5614 | $4.8626 | $0.3476 | $0.3039 | −12.6% | 62,843 → 48,204 | 1,337,344 → 1,186,688 | 78 → 65 |
| 2 | 16 / 16 | 100% / 100% | 16 / 16 | $5.2649 | $4.6291 | $0.3291 | $0.2893 | −12.1% | 56,668 → 51,987 | 1,279,488 → 1,032,448 | 70 → 59 |
| 3 | 16 / 16 | 100% / 100% | 16 / 16 | $5.2822 | $5.1528 | $0.3301 | $0.3221 | −2.4% | 57,115 → 68,896 | 1,294,336 → 1,036,032 | 71 → 60 |

## Aggregate

| Metric | Baseline | Context Broker |
|---|---:|---:|
| Verified tasks (all runs) | 48 / 48 | 48 / 48 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 48 | 48 |
| Total cost | $16.1086 | $14.6445 |
| Overall CVT (sum cost / sum verified) | $0.3356 | $0.3051 |
| Mean per-seed CVT | $0.3356 | $0.3051 |
| Uncached input tokens | 176,626 | 169,087 |
| Cache read tokens | 3,911,168 | 3,255,168 |
| Output tokens | 35,013 | 32,829 |
| Model turns | 219 | 184 |

**CVT change:** mean paired reduction **9.0%**, median 12.1%, 95% bootstrap CI [2.4%, 12.6%]; overall cost-weighted reduction **9.1%**; wins/losses/ties: **3/0/0**.

## Notes

- Each seed is a full paired real-agent run on the same benchmark repository; arms are interleaved step by step, both start with empty manifests. Priorities are permuted per seed.
- Agent: Claude Code CLI (`opencode-go/deepseek-v4.1-flash`), persistent sessions, hidden verifier, out-of-scope edits rolled back.
- The harness calls Context Broker REST; the agent does not call MCP tools directly in this pilot.
- Small n (one run per seed, 16 tasks per arm per run): bootstrap CI is indicative; this is a pilot, not a powered benchmark.
- Cost is CLI-reported `total_cost_usd`; infrastructure/latency/human review are excluded. Only completed seed files in this directory are included; aborted/debug runs are excluded.
- Full per-seed details: `real-agent-seed-<n>.md` / `.json`; summary JSON: `real-agent-summary.json`; chart: `real-agent-chart.png` / `.svg`.
