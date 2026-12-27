# Real-agent pilot — aggregated results

Generated: 2026-12-26T18:39:35.835Z
Runs (seeds): 1, 2, 3, 4, 5  ·  model: `opencode-go/deepseek-v4.1-flash`  ·  tasks: 8 per arm per run, 2 agents.

![CVT chart](real-agent-chart.png)

## Per-seed table

| Seed | Verified (base / broker) | Pass (base / broker) | Attempts (base / broker) | Cost base | Cost broker | CVT base | CVT broker | Δ CVT | Uncached input (base → broker) | Cache read (base → broker) | Turns (base → broker) |
|---:|---|---|---|---:|---:|---:|---:|---:|---|---|---|
| 1 | 8 / 8 | 100% / 100% | 8 / 8 | $1.6197 | $1.3072 | $0.2025 | $0.1634 | −19.3% | 57,115 → 29,666 | 480,256 → 436,480 | 34 → 30 |
| 2 | 8 / 8 | 100% / 100% | 8 / 8 | $1.5151 | $1.5047 | $0.1894 | $0.1881 | −0.7% | 36,164 → 38,930 | 502,144 → 464,128 | 35 → 32 |
| 3 | 8 / 8 | 100% / 100% | 8 / 8 | $1.7531 | $1.5568 | $0.2191 | $0.1946 | −11.2% | 55,028 → 39,885 | 483,840 → 499,968 | 37 → 34 |
| 4 | 8 / 8 | 100% / 100% | 8 / 8 | $1.4200 | $1.4584 | $0.1775 | $0.1823 | +2.7% | 31,239 → 38,225 | 509,696 → 429,568 | 37 → 30 |
| 5 | 8 / 8 | 100% / 100% | 8 / 8 | $1.7267 | $1.4789 | $0.2158 | $0.1849 | −14.4% | 56,400 → 38,543 | 486,912 → 427,776 | 40 → 30 |

## Aggregate

| Metric | Baseline | Context Broker |
|---|---:|---:|
| Verified tasks (all runs) | 40 / 40 | 40 / 40 |
| Pass rate | 100.0% | 100.0% |
| Agent attempts | 40 | 40 |
| Total cost | $8.0346 | $7.3060 |
| Overall CVT (sum cost / sum verified) | $0.2009 | $0.1827 |
| Mean per-seed CVT | $0.2009 | $0.1827 |
| Uncached input tokens | 235,946 | 185,249 |
| Cache read tokens | 2,462,848 | 2,257,920 |
| Output tokens | 21,720 | 20,064 |
| Model turns | 183 | 156 |

**CVT change:** mean paired reduction **8.6%**, median 11.2%, 95% bootstrap CI [1.4%, 15.7%]; overall cost-weighted reduction **9.1%**; wins/losses/ties: **4/1/0**.

## Notes

- Each seed is a full paired real-agent run on the same benchmark repository; arms are interleaved step by step, both start with empty manifests. Priorities are permuted per seed.
- Agent: Claude Code CLI (`opencode-go/deepseek-v4.1-flash`), persistent sessions, hidden verifier, out-of-scope edits rolled back.
- The harness calls Context Broker REST; the agent does not call MCP tools directly in this pilot.
- Small n (one run per seed, 8 tasks per arm per run): bootstrap CI is indicative; this is a pilot, not a powered benchmark.
- Cost is CLI-reported `total_cost_usd`; infrastructure/latency/human review are excluded. One earlier debugging run (seed 1 baseline, ~$1.56) failed due to a harness bug and is excluded.
- Full per-seed details: `real-agent-seed-<n>.md` / `.json`; summary JSON: `real-agent-summary.json`; chart: `real-agent-chart.png` / `.svg`.
