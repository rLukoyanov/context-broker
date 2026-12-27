# Context Broker — simulation A/B report

Generated: 2026-12-26T17:25:16.142Z

Deterministic scheduling simulation: same generated workload, simulated agents, and cost model for both arms. Only the scheduler differs: plain priority/FIFO queue (`without broker`) vs Context Broker next_task/scoring (`with broker`). Model-visible dispatch overhead mode: `model_visible`.

## Assumptions

- Pricing (USD / 1M tokens): input $3, output $15, cache read $0.3.
- Simulated agent: 800 base prompt tokens, 2 base turns, 200 output tokens per turn, 300 extra output tokens per edit, diff refresh capped at 400 tokens.
- Broker dispatch overhead accounting: `model_visible` — only the concise text returned to the model in the MCP text block is counted; structuredContent stays with the harness.
- Both arms receive accurate telemetry from the simulated harness. The broker arm uploads a manifest snapshot before next_task; the baseline arm uses its own memory without manifests.
- Failure plans are fixed per task/seed and identical in both arms (all tasks eventually succeed within max_failures=3), so the pass-rate guardrail is constant in this simulation and is not evidence about real LLM quality.
- Infrastructure/scheduler compute, network latency, and human review cost are excluded; only model token cost is counted.

## Cost and primary result

| Scenario | Seeds | CVT without broker | CVT with broker | Δ CVT (paired mean) | Relative reduction (mean) | 95% bootstrap CI | Wins / losses / ties |
|---|---:|---:|---:|---:|---:|---|---|
| `affinity_2_agents` | 50 | $0.0494 | $0.0414 | -$0.0080 | 16.3% | [15.0%, 17.3%] | 50 / 0 / 0 |
| `affinity_2_agents_no_failures` | 50 | $0.0386 | $0.0308 | -$0.0078 | 20.2% | [18.6%, 21.8%] | 50 / 0 / 0 |
| `affinity_4_agents` | 50 | $0.0546 | $0.0437 | -$0.0109 | 19.9% | [17.8%, 22.0%] | 50 / 0 / 0 |
| `null_independent` | 50 | $0.0336 | $0.0341 | +$0.0005 | -1.6% | [-1.6%, -1.6%] | 0 / 50 / 0 |

CVT = total model cost / verified tasks; lower is better. Wins/losses/ties = seeds where with-broker CVT was lower/higher/equal.

## Token and behavior breakdown (mean per verified task)

| Scenario | Tokens without → with | New context tokens | Carry tokens | Output tokens | Read calls | Attempts | Turns | Pass rate (without / with) |
|---|---|---|---|---|---|---|---|---|
| `affinity_2_agents` | 46,277 → 31,482 | 1,485 → 1,032 | 38,989 → 25,040 | 1,318 → 1,213 | 1.41 → 0.88 | 1.33 → 1.33 | 5.1 → 4.6 | 100.00% / 100.00% |
| `affinity_2_agents_no_failures` | 34,396 → 21,716 | 1,413 → 838 | 28,451 → 16,792 | 1,020 → 913 | 1.23 → 0.69 | 1.00 → 1.00 | 4.0 → 3.4 | 100.00% / 100.00% |
| `affinity_4_agents` | 43,241 → 27,607 | 2,385 → 1,481 | 34,291 → 20,243 | 1,459 → 1,297 | 2.11 → 1.30 | 1.33 → 1.33 | 5.8 → 5.0 | 100.00% / 100.00% |
| `null_independent` | 16,403 → 16,579 | 1,187 → 1,187 | 10,668 → 10,668 | 1,100 → 1,100 | 1.00 → 1.00 | 1.00 → 1.00 | 4.0 → 4.0 | 100.00% / 100.00% |

## Token decomposition detail

| Scenario | Arm | Prompt input | New context | Carry | Output | Total | Dispatch overhead |
|---|---|---:|---:|---:|---:|---:|---:|
| `affinity_2_agents` | without broker | 4,485 | 1,485 | 38,989 | 1,318 | 46,277 | 111 |
| `affinity_2_agents` | with broker | 4,197 | 1,032 | 25,040 | 1,213 | 31,482 | 162 |
| `affinity_2_agents_no_failures` | without broker | 3,512 | 1,413 | 28,451 | 1,020 | 34,396 | 84 |
| `affinity_2_agents_no_failures` | with broker | 3,173 | 838 | 16,792 | 913 | 21,716 | 122 |
| `affinity_4_agents` | without broker | 5,106 | 2,385 | 34,291 | 1,459 | 43,241 | 111 |
| `affinity_4_agents` | with broker | 4,587 | 1,481 | 20,243 | 1,297 | 27,607 | 163 |
| `null_independent` | without broker | 3,448 | 1,187 | 10,668 | 1,100 | 16,403 | 62 |
| `null_independent` | with broker | 3,623 | 1,187 | 10,668 | 1,100 | 16,579 | 106 |

## How to reproduce

```bash
npm run db:up
npm run eval:sim -- --seeds=50 --scenarios=affinity_2_agents,affinity_2_agents_no_failures,affinity_4_agents,null_independent
```

Raw per-seed results are in `eval/results/simulation-latest.json`.
