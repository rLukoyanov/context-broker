# Сравнительные графики (локальные прогоны, 2026-12-28)

Эти графики не генерируются `make results` — они построены по отдельным прогонам сравнения baseline (плоская очередь) vs Context Broker и по уже сохранённым отчётам симуляции/пилотов.

## plain_queue_vs_broker

- Сценарий: 5000 ready-задач, 50 воркеров, context-политика; PostgreSQL `localhost:54329`.
- **Простая SQL-очередь** (`FOR UPDATE SKIP LOCKED`, без HTTP/скоринга/lease/decision log): 4.85 с, **1030.5 задач/с**, lease p50 25.0 мс / p95 47.7 мс, complete p50 20.2 мс / p95 38.7 мс.
- **Context Broker** (`-race` сервер, тот же объём): 58.57 с, **85.4 задач/с**, 0 ошибок, 5000 done / 5000 completed leases; `next_task` p50 284.7 мс / p95 440.2 мс / p99 540.3 мс; `complete` p50 305.4 мс / p95 437.5 мс.
- Вывод: брокер ~12× медленнее голой SQL-очереди из-за глобального advisory lock, HTTP, скоринга, lease/decision/idempotency overhead — это осознанный MVP-компромисс (см. `go/README.md`, раздел «Почему так»).

## steps_and_tokens

- Источники: `eval/results/simulation-latest.md`, `pilot/results/hard/real-agent-summary.md`, `pilot/results/real-agent-summary.md`.
- Симуляция (paired mean, relative CVT reduction): affinity-сценарии **−16.3% / −20.2% / −19.9%**, null-сценарий **+1.6%**; токены/задача **−32% / −36.9% / −36.2%**.
- Hard pilot: CVT **$0.3356 → $0.3051 (−9.1%)**, токены/задача **85.9k → 72.0k (−16.1%)**, turns **4.56 → 3.83**.
- Simple pilot: CVT **$0.2009 → $0.1827 (−9.1%)**, токены/задача **68.0k → 61.6k (−9.5%)**, turns **4.58 → 3.90**.

Файлы: `plain_queue_vs_broker.{png,svg}`, `steps_and_tokens.{png,svg}`.
