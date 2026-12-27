# Context Broker

**Context-aware pull-брокер задач для AI-агентов.** Агент по запросу получает следующую задачу из пула; брокер выбирает её по ожидаемой стоимости добавления/удержания контекста, свежести версий, вероятности успеха и политикам пула. Подробно о продукте — в [PRD](docs/PRD.md), контракты — в [API & MCP Specification](docs/API_MCP_SPEC.md).

> Статус: **MVP (M0)** — рабочий сервер с REST API, MCP-сервером, Postgres, планировщиком правил v0, lease/fencing, версиями контекста, верификацией, decision log и метриками. См. [границы MVP](#что-реализовано-в-mvp).

## Стек

- **Node.js 20+ / TypeScript**, Express 5.
- **PostgreSQL 17** (Docker Compose).
- **MCP TypeScript SDK v2** (`@modelcontextprotocol/server`, `@modelcontextprotocol/express`, `@modelcontextprotocol/node`), Streamable HTTP.
- **Zod 4** для валидации REST и MCP-инструментов.
- **Vitest** для unit/integration-тестов, `tsx` для запуска TS.

## Быстрый старт

Требования: Node.js 20+, npm, Docker (для Postgres).

```bash
npm install
cp .env.example .env
npm run db:up          # Postgres на localhost:54329
npm run db:migrate     # применить migrations/001_init.sql
npm run dev            # http://127.0.0.1:8787 (REST /v1, MCP /v1/mcp, health /health)
```

Или production-режим:

```bash
npm run build
npm start
```

Проверка:

```bash
curl http://127.0.0.1:8787/health
# {"status":"ok","service":"context-broker","version":"0.1.0"}
```

`npm start`/`npm run dev` по умолчанию сами применяют миграции (`CB_AUTO_MIGRATE=true`). В production задайте собственный `CB_ADMIN_TOKEN` и отключите dev-дефолт.

### Переменные окружения

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `DATABASE_URL` | `postgres://context_broker:context_broker@localhost:54329/context_broker` | Postgres |
| `HOST` | `127.0.0.1` | Адрес прослушивания |
| `PORT` | `8787` | Порт |
| `CB_ADMIN_TOKEN` | dev-токен `cb_adm_dev_token_change_me` | Admin bearer-токен; обязателен в production |
| `CB_WORKSPACE_ID` | `ws_default` | Workspace MVP (один на процесс) |
| `CB_ALLOWED_HOSTS` | — | Comma-separated allowlist для Host (нужен при `HOST=0.0.0.0`/за прокси) |
| `CB_ALLOWED_ORIGINS` | — | Comma-separated allowlist для Origin (MCP/Express) |
| `CB_AUTO_MIGRATE` | `true` | Применять миграции при старте |
| `LEASE_SWEEP_INTERVAL_MS` | `5000` | Частота фонового истечения lease |
| `CB_PRICE_INPUT_PER_MTOK` | `3.0` | Цена входных токенов, USD / 1M |
| `CB_PRICE_OUTPUT_PER_MTOK` | `15.0` | Цена выходных токенов, USD / 1M |
| `CB_PRICE_CACHE_READ_PER_MTOK` | `0.3` | Цена чтения prompt cache, USD / 1M |
| `CB_PRICE_CACHE_WRITE_PER_MTOK` | `3.75` | Цена записи prompt cache, USD / 1M |
| `CB_EXPECTED_TURNS` | `6` | Оценка числа оставшихся ходов для carry cost |
| `CB_EXPECTED_OUTPUT_TOKENS` | `2500` | Базовая оценка output-токенов для cost_compute |
| `CB_REFRESH_TOKEN_CAP` | `400` | Верхняя оценка токенов diff при `must_refresh` |

Тарифная таблица — стартовая; в MVP она одна на все модели/провайдеры. Для реальных пилотов нужно несколько тарифов (см. PRD).

## Как это работает

```text
Artifacts (versions/content/ACL) ──┐
Pools / Tasks (needs, deps, locks) ─┼──► Scheduler ──► next_task (lease + task packet + context delta)
Sessions (context manifests) ───────┘         ▲
                                               │ complete/fail/release/renew, telemetry, verification
                                         Agent (MCP/REST)
```

1. **Context Broker** хранит пулы, задачи, артефакты с версиями, сессии и их манифесты контекста.
2. Агент вызывает `next_task` (MCP/REST), когда готов взять работу.
3. Планировщик:
   - отбирает кандидатов через `artifact → task` индекс + top-K по приоритету/SLA;
   - проверяет capability/model, зависимости, path-локи по `write_scope`, лимиты lease и бюджет;
   - строит `context_delta` (`already_available`, `must_read`, `must_refresh`, `optional`, `do_not_reload`);
   - считает score `V × p_success / (cost_add + cost_carry + cost_switch + cost_compute + cost_rework + risk)`;
   - выдаёт lease с TTL, fencing token и pinned-версиями.
4. Агент добирает недостающий контекст через `get_context` / свои инструменты, работает и вызывает `complete_task` (или `fail_task` / `release_task`).
5. При закрытии lease записи манифеста для `write_scope`/`artifacts_touched` инвалидируются (`unknown`/`cold`), чтобы агент не использовал старую версию изменённого файла.
6. Фоновый worker истекает просроченные lease; `report_usage`/события обновляют манифест, бюджет и usage.

### Что уже проверено тестами

- выбор «горячей» задачи с малым дельтом вместо более приоритетной холодной;
- long-poll `next_task` с пробуждением при появлении задачи и `WAIT_TIMEOUT` при таймауте;
- path-локи: пересекающиеся `write_scope` не выдаются параллельно;
- `must_refresh` для устаревшей версии в манифесте;
- инвалидация контекста после завершения задачи;
- idempotent replay `next_task` / `complete_task`;
- `FENCING_TOKEN_MISMATCH`, `LEASE_EXPIRED`, sweep просроченных lease, повторная попытка с новым fencing token;
- `fail_task`: mechanical → та же сессия, approach → другая сессия, лимит `max_failures`;
- `release_task` и `TOO_MANY_RELEASES`;
- внешняя верификация: submitted lease не блокирует новую задачу, passed → done, failed → requeue/failed;
- авторизация session-токенов, ACL артефактов, закрытие сессии с revoke, бюджетный лимит, зависимости и циклы;
- MCP-инструменты через реальный `@modelcontextprotocol/client` (Streamable HTTP).

## Тесты и проверки

```bash
npm run db:up        # Postgres должен быть запущен
npm test             # unit + integration + MCP (создаёт context_broker_test и применяет миграции)
npm run typecheck    # src + eval + scripts
npm run build
npm run smoke        # после build; поднимает dist/index.js и вызывает MCP как реальный клиент
npm run eval:sim -- --seeds=50   # A/B симуляция: без брокера vs с брокером (~1.5 минуты)
CB_PILOT_CONFIRM=1 npm run pilot:real -- --seed=N  # реальный Claude Code CLI A/B для seed N; тратит токены и время
npm run pilot:report   # агрегат всех pilot/results/real-agent-seed-*.json + таблицы + график
```

Тестовая БД: `postgres://context_broker:context_broker@localhost:54329/context_broker_test` (см. `vitest.config.ts` и `tests/test-env.ts`). Каждый интеграционный тест очищает таблицы.

## A/B оценка эффекта

Подробный план тестов и протокол реального пилота — [docs/EVALUATION.md](docs/EVALUATION.md). Симуляция (50 seed’ов, 4 сценария, одинаковая нагрузка и модель стоимости для обоих плеч; основная таблица — модель видит компактный MCP-текст `next_task`):

| Сценарий | CVT без | CVT с | Снижение CVT | 95% CI |
|---|---:|---:|---:|---|
| `affinity_2_agents` (2 агента, mixed failures) | $0.0494 | $0.0414 | **16.3%** | [15.0%, 17.3%] |
| `affinity_2_agents_no_failures` (чистая locality) | $0.0386 | $0.0308 | **20.2%** | [18.6%, 21.8%] |
| `affinity_4_agents` (4 агента) | $0.0546 | $0.0437 | **19.9%** | [17.8%, 22.0%] |
| `null_independent` (негативный контроль, без общей локальности) | $0.0336 | $0.0341 | **−1.6%** | [−1.6%, −1.6%] |

Чувствительность: если считать в overhead **весь JSON-ответ** `next_task` (пессимистичная оценка), снижение на affinity-сценариях составляет 8.1–12.4%, а на `null_independent` брокер проигрывает 9.3%. Основной режим ближе к реальному MCP-клиенту: модель видит короткий text-блок, а полный `structuredContent` остаётся harness’у. Дополнительно включён **locality gate**: если ни одна готовая задача не переиспользует контекст сессии, брокер откатывается на priority без context-scoring.

Это **детерминированная симуляция планировщика**, а не замер реальных LLM: pass rate в ней фиксирован, а качество на живых моделях должен проверить отдельный пилот. Полный отчёт: [eval/results/simulation-latest.md](eval/results/simulation-latest.md) (model-visible) · [simulation-full-json.md](eval/results/simulation-full-json.md) (pessimistic JSON). Реальный LLM-пилот описан в [docs/EVALUATION.md](docs/EVALUATION.md).

### Реальные пилоты (Claude Code CLI): усложнённый бенчмарк

Задачи усложнены и увеличены: 4 модуля × 4 задачи = **16 задач на плечо за прогон** (`greet` → `farewell` → `initials` → `formatProfile`), 2 агента, 3 seed’а. Запуск: `CB_PILOT_CONFIRM=1 npm run pilot:real -- --seed=N`, агрегат — `npm run pilot:report`.

| Метрика | Baseline (без брокера) | Context Broker |
|---|---:|---:|
| Verified tasks / pass rate | 48 / 48, 100% | 48 / 48, 100% |
| Стоимость | $16.1086 | $14.6445 |
| Overall CVT | $0.3356 | $0.3051 (**−9.1%**) |
| Mean paired CVT reduction по seed’ам | — | **9.0%** (медиана 12.1%, 95% CI [2.4%, 12.6%]) |
| Побед / поражений | — | **3 / 0** |
| Uncached input tokens | 176 626 | 169 087 |
| Cache read tokens | 3 911 168 | 3 255 168 |
| Output tokens | 35 013 | 32 829 |
| Model turns | 219 | 184 |

По seed’ам Δ CVT: −12.6%, −12.1%, −2.4%. Это по-прежнему небольшой pilot (3 seed’а, одна модель), но задачи сложнее и их вдвое больше на прогон; ограничения — в [docs/EVALUATION.md](docs/EVALUATION.md).

- [Таблица и агрегат (hard)](pilot/results/hard/real-agent-summary.md) · [JSON](pilot/results/hard/real-agent-summary.json) · [HTML-отчёт](pilot/results/hard/real-agent-report.html)
- [График PNG](pilot/results/hard/real-agent-chart.png) · [SVG](pilot/results/hard/real-agent-chart.svg)
- По seed’ам: [seed 1](pilot/results/hard/real-agent-seed-1.md), [seed 2](pilot/results/hard/real-agent-seed-2.md), [seed 3](pilot/results/hard/real-agent-seed-3.md)

<details>
<summary>Предыдущий простой пилот (5 seed’ов × 8 задач/плечо)</summary>

Mean paired CVT reduction 8.6%, overall −9.1% ($0.2009 → $0.1827), wins/losses 4/1; отчёты лежат в `pilot/results/` (без подпапки `hard`).

</details>

## MCP

- Endpoint: `POST /v1/mcp` (Streamable HTTP).
- Аутентификация: `Authorization: Bearer cb_sess_...` — **только session-токен**, полученный при `POST /v1/sessions`.
- Сервер привязан к сессии из токена; `session_id` в аргументы инструментов не передаётся.
- Инструменты: `next_task`, `peek_next`, `renew_lease`, `complete_task`, `fail_task`, `release_task`, `get_context`, `report_usage`.
- `next_task` возвращает два представления: компактный `content.text` для LLM и полный `structuredContent` для harness. Именно компактный текст учитывается в основном режиме A/B-симуляции; если клиент отдаёт модели весь `structuredContent`, смотрите пессимистичную оценку в [docs/EVALUATION.md](docs/EVALUATION.md).

Пример конфигурации MCP-клиента (конкретные имена полей зависят от клиента):

```json
{
  "mcpServers": {
    "context-broker": {
      "type": "http",
      "url": "http://127.0.0.1:8787/v1/mcp",
      "headers": {
        "Authorization": "Bearer cb_sess_REPLACE_WITH_SESSION_TOKEN"
      }
    }
  }
}
```

Типичный цикл агента:

```text
next_task(wait_seconds=25, request_id="...")
  → lease + task + context_delta
get_context(artifact_id=..., mode="diff", since_version=...)
  → только недостающее
renew_lease(lease_id, fencing_token, extend_seconds?)  # если работа затянулась
complete_task(lease_id, fencing_token, summary, verification={checks:[...]}, request_id="...")
  → done | verification_pending
```

> `next_task` может ждать до 25 секунд (long-poll); клиентский таймаут MCP-вызова должен быть больше 30 секунд. Для тестов/автоматизации передавайте `wait_seconds: 0`.

## REST API

Base URL: `http://127.0.0.1:8787/v1`. Полная спецификация — [docs/API_MCP_SPEC.md](docs/API_MCP_SPEC.md).

Минимальный сценарий через curl:

```bash
export CB=http://127.0.0.1:8787/v1
export ADMIN="Authorization: Bearer ${CB_ADMIN_TOKEN:-cb_adm_dev_token_change_me}"

# 1. Артефакт
curl -sS -X POST "$CB/artifacts/versions" -H "$ADMIN" -H 'Content-Type: application/json' -d '{
  "ref":"repo://shop/foo.go","kind":"file","version":"v1","size_tokens":1840,
  "content":"package shop\nfunc Foo() error { return nil }\n","content_type":"text/x-go",
  "acl":["team:backend"],"trust":"source_code"
}'

# 2. Пул
curl -sS -X POST "$CB/pools" -H "$ADMIN" -H 'Content-Type: application/json' -d '{
  "name":"Backend tests","allowed_capabilities":["repo:shop","lang:go"],
  "allowed_models":["anthropic/*"],"max_active_leases":4,"per_session_max_leases":1,
  "lease_ttl_seconds":900,"lease_max_seconds":3600
}'

# 3. Задача (используйте id артефакта и пула из ответов выше)
curl -sS -X POST "$CB/tasks" -H "$ADMIN" -H 'Content-Type: application/json' -d '{
  "pool_id":"pool_...","title":"Покрыть тестами foo.go","goal":"unit-тесты",
  "priority":60,"value":3,"capabilities":["testing"],
  "context_needs":[{"artifact_id":"art_...","necessity":"must","operation":"edit"}],
  "verification":{"mode":"evidence","required_evidence":["tests"]}
}'

# 4. Сессия (вернёт session_token — показывается один раз)
curl -sS -X POST "$CB/sessions" -H "$ADMIN" -H 'Content-Type: application/json' -d '{
  "agent":{"key":"claude-code","name":"agent-1","capabilities":["repo:shop","lang:go","testing"],"provider":"anthropic","model":"claude-sonnet-4-5"},
  "pool_ids":["pool_..."],"acl_subjects":["team:backend"],"context_window_tokens":200000,
  "budget":{"limit_usd":5,"hard_limit":true}
}'

# 5. next_task от имени сессии
curl -sS -X POST "$CB/sessions/sess_.../next-task" \
  -H "Authorization: Bearer cb_sess_..." -H 'Idempotency-Key: next-1' \
  -H 'Content-Type: application/json' -d '{"wait_seconds":0}'
```

## Структура проекта

```text
context-broker/
├── src/
│   ├── index.ts              # запуск, expiry worker, graceful shutdown
│   ├── config.ts             # env, pricing, тюнинг скоринга
│   ├── db.ts / errors.ts / utils.ts / notifier.ts / auth.ts / idempotency.ts
│   ├── schemas.ts            # Zod-схемы REST + MCP
│   ├── migrate.ts            # migration runner
│   ├── domain/
│   │   ├── model.ts          # строки БД, сериализация, типы
│   │   ├── locks.ts          # path-локи и префиксные ключи
│   │   └── scoring.ts        # context delta + score v0
│   ├── services/
│   │   ├── pools.ts / tasks.ts / artifacts.ts / sessions.ts
│   │   ├── scheduler.ts      # next_task, peek_next, кандидаты, lease
│   │   ├── leases.ts         # heartbeat/complete/fail/release/verification
│   │   ├── lease-core.ts     # lease helpers, expiry sweep, invalidation
│   │   ├── context.ts        # get_context (full/excerpt/diff, ACL)
│   │   ├── decisions.ts / metrics.ts
│   ├── http/app.ts           # Express, REST, error handler
│   └── mcp/server.ts         # MCP tools поверх тех же сервисов
├── migrations/001_init.sql
├── scripts/smoke.ts
├── tests/                    # unit + integration + MCP
├── eval/                     # A/B simulation benchmark + results
│   ├── run-simulation.ts
│   ├── sim/                  # workload, cost model, baseline, broker arm, report
│   └── results/              # simulation-latest.* / simulation-full-json.*
├── pilot/                    # real-agent A/B pilot on Claude Code CLI
│   ├── run-real-pilot.ts
│   ├── workload.ts / repo-template.ts / claude.ts
│   ├── aggregate-real-pilot.ts / plot_real_pilot.py
│   └── results/              # real-agent-summary.*, real-agent-report.html, chart, per-seed reports
├── docs/PRD.md
├── docs/API_MCP_SPEC.md
├── docs/EVALUATION.md        # гипотезы, набор тестов, результаты, протокол реального пилота
├── docker-compose.yml
└── .env.example
```

## Что реализовано в MVP

- Пулы: создание/список/получение/`PATCH`, capability/model-фильтры, лимиты, TTL/max lease, SLA, fairness-группа, бюджет.
- Задачи: создание/список/получение/`PATCH`/отмена, зависимости (с проверкой циклов), `write_scope` (в т.ч. автовывод из `context_needs`), `verification`, `max_failures`, `max_releases`.
- Артефакты: регистрация версий (идемпотентная), контент/URI, ACL, trust, размеры в токенах; получение метаданных.
- Сессии: создание с session-токеном, `pool_ids`, ACL, frame, бюджет; `PATCH`, закрытие с revoke/без.
- Манифест контекста: `GET`/`PUT` (optimistic `base_revision`), события `artifacts_seen`, `artifact_evicted`, `usage`, `compaction`, `reset`; источник `gateway/hooks/sdk` запрещён для session-токена.
- `next_task`: long-poll до 25 с, top-K кандидаты, scoring v0, locality gate (fallback priority/FIFO, если ни один кандидат не переиспользует контекст сессии), SLA-aging, soft-avoidance сессии после approach/context_lost; компактный text-блок для модели + полный `structuredContent` для harness.
- Ограничения: per-session/per-pool lease limits, path-локи, зависимости, capability/model, ACL, hard budget.
- Lease: TTL, heartbeat с `max_expires_at`, fencing, expiry worker, идемпотентность, закрытие и инвалидация контекста.
- `complete_task` (evidence/external/manual), `fail_task`, `release_task`, внешняя/ручная верификация.
- `peek_next`, `get_context` (full/excerpt/diff, default pinned version из активного lease, ACL), `report_usage`.
- Decision log (`leased`/`no_task`/`preview`) с top-3 кандидатами и компонентами score.
- Метрики: CVT, pass rate, rework rate, p95 wait, токены по категориям, by_assurance, fairness-группы.
- MCP-сервер (все 8 инструментов) через Streamable HTTP и REST-эквиваленты.
- Docker Compose Postgres, миграции, smoke-скрипт, unit/интеграционные/MCP-тесты (`tests/`).

## Осознанные ограничения MVP

- **Один workspace на процесс**: `CB_WORKSPACE_ID`; отдельного multi-tenant SaaS-слоя и OAuth нет.
- **Нет отдельной роли verifier/ingest**: верификацию и «доверенные» источники манифеста выполняет admin-токен.
- **Идемпотентность**: реализована для runtime-операций (`next_task`, heartbeat/complete/fail/release). Admin `POST /pools`, `/tasks`, `/sessions`, `/artifacts/versions` не оборачиваются в `Idempotency-Key` (кроме естественной идемпотентности регистрации версии).
- **Long-poll wake-up**: in-process notifier + fallback-опрос БД каждые 250 мс; для нескольких инстансов нужен внешний pub/sub (Redis/NOTIFY) и распределённая блокировка выдачи.
- **Планировщик**: выдача lease сериализуется транзакционным advisory lock (глобальный для процесса/БД) — безопасно и просто для MVP, но не для высокого RPS. Глобального batch-планировщика (min-cost flow/CP-SAT) и обучения `p_success` пока нет.
- **Телеметрия**: hooks/gateway/SDK-адаптеры не реализованы; автообновление манифеста идёт через `PUT /context-manifest`, `POST /context-events` или `report_usage`.
- **Handoff/retire**: решение «закрыть сессию и передать состояние» и handoff-пакеты не реализованы.
- **Коннекторы** Jira/Linear/GitHub/Sentry и вебхуки не реализованы.
- **Prompt cache**: оценка `cache.state` вероятностная; реальные метрики кэша провайдера в MVP не считываются автоматически (usage приходит из событий/`complete_task`).
- **UI/дашборд** отсутствуют; метрики и решения доступны через API и логи.
- **MCP resources/prompts** не реализованы; только tools.
- **MCP-совместимость**: сервер реализует Streamable HTTP на базе SDK v2; проверен клиентом `@modelcontextprotocol/client` v2. Для старых клиентов, возможно, потребуется проверить negotiate-режим (SDK поддерживает legacy stateless fallback).
- **Verification**: режим `evidence` доверяет evidence, переданному агентом; для строгой защиты CVT используйте `external`/`manual` и разделяйте assurance level в метриках.
- **Безопасность**: dev-токен по умолчанию, нет rate limiting, SSO и аудита действий администратора; перед внешним деплоем нужны TLS, секреты, ограничение Host/Origin и ревью ACL.
- **Миграции**: один SQL-файл; для развития нужна нормальная последовательность миграций и rollback-политика.

## Следующие шаги

1. **V1-адаптер телеметрии**: hooks/gateway для Claude Agent SDK / OpenHands, автоматический `PUT /context-manifest` и usage из ответов провайдера.
2. **Граф кода**: tree-sitter/LSP/SCIP + git co-change для автопрофиля `context_needs`.
3. **Batch-планировщик и shadow/A-B** для проверки H1 (≥20% CVT).
4. **Handoff/retire** и `frame`-версии для сессий.
5. **Коннекторы и UI-дашборд** для пилотов.

Подробный план и критерии выхода — в [PRD](docs/PRD.md).
