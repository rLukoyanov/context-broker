# Промпт: реализация Context Broker на Go

Ты — senior Go-инженер. Реализуй MVP **Context Broker** на Go в этом репозитории.

## 0. Что уже есть и что нужно сделать

В репозитории уже есть рабочая TypeScript-реализация MVP и документация:

- `docs/PRD.md` — продуктовые требования, доменная модель, скоринг, метрики, ограничения.
- `docs/API_MCP_SPEC.md` — контракт REST API, MCP-инструментов, lease/fencing, ошибок, схем данных.
- `docs/EVALUATION.md` — результаты проверок и известные ограничения MVP.
- `migrations/001_init.sql` — схема PostgreSQL.
- `src/` — рабочая TypeScript-реализация (эталон поведения).
- `tests/` — 26 unit/integration/MCP-тестов, покрывающих ключевые инварианты.
- `eval/`, `pilot/` — симуляция и реальные A/B-пилоты; их перенос на Go в MVP не обязателен.

Нужно создать **Go-реализацию серверной части** в новом каталоге `go/` с собственным `go.mod`. Не переписывай TypeScript-код и документацию; Go-сервис не должен зависеть от Node.js.

## 1. Источники истины

Приоритет при расхождениях:

1. `docs/API_MCP_SPEC.md` — контракт API/MCP.
2. `docs/PRD.md` — продуктовые правила и ограничения.
3. `tests/` — ожидаемое поведение и инварианты.
4. `src/` — референсная реализация, если первые три источника допускают трактовку.

Не меняй контракт API «по своему вкусу». Если найдёшь реальное противоречие в спеке — выбери вариант из TS-реализации и явно опиши расхождение в финальном отчёте.

## 2. Стек и ограничения

- Go 1.24+ (используй установленную версию, не ниже).
- HTTP: `net/http` (Go 1.22+ routing patterns) или `chi/v5`; допустим `gorilla/mux`.
- PostgreSQL: `pgx/v5` + `pgxpool`; без ORM.
- Миграции: SQL-файлы в `go/migrations/`, встроенные через `//go:embed`, собственный runner с таблицей `schema_migrations`. Перенеси схему `migrations/001_init.sql` как `go/migrations/0001_init.sql`. Помни: `schema_migrations` создаёт runner, а не миграция.
- MCP: официальный Go SDK `github.com/modelcontextprotocol/go-sdk` (актуальная версия по документации SDK) с Streamable HTTP. Если выбранная версия SDK не позволяет надёжно связать MCP-вызов с аутентифицированной сессией или не поддерживает нужный транспорт — допустимо реализовать минимальный JSON-RPC 2.0/MCP-слой вручную; контракт инструментов важнее выбора SDK.
- Логирование: `log/slog`; конфиг из env (`.env` можно поддержать `godotenv` или Makefile).
- Не тяни тяжёлые фреймворки, ORM, Kafka, Redis, Temporal и т.п. в MVP.
- `context.Context` — везде: БД, HTTP, long-poll, фоновые операции. Graceful shutdown по SIGINT/SIGTERM, корректное закрытие пула БД и HTTP-сервера.

Ориентировочная структура:

```text
go/
├── go.mod
├── cmd/
│   └── context-broker/main.go
├── internal/
│   ├── config/config.go
│   ├── db/{db,migrate}.go
│   ├── domain/{types,locks,scoring,render}.go
│   ├── service/{pools,tasks,artifacts,sessions,scheduler,leases,lease_core,context,decisions,metrics}.go
│   ├── httpapi/{app,auth,errors,handlers}.go
│   └── mcp/server.go
├── migrations/0001_init.sql
├── internal/.../*_test.go
└── README.md
```

## 3. Обязательная функциональность (MVP-паритет)

Реализуй все эндпоинты из `docs/API_MCP_SPEC.md`:

**Control plane (admin bearer-токен):**

- `POST/GET /v1/pools`, `GET/PATCH /v1/pools/{pool_id}`;
- `POST/GET /v1/tasks`, `GET/PATCH /v1/tasks/{task_id}`, `POST /v1/tasks/{task_id}/cancel`;
- `POST /v1/artifacts/versions`, `GET /v1/artifacts/{id}`, `GET /v1/artifacts/{id}/versions/{version}`;
- `POST /v1/sessions`, `GET/PATCH /v1/sessions/{id}`, `POST /v1/sessions/{id}/close`;
- `POST /v1/tasks/{id}/verifications`;
- `GET /v1/decisions/{id}`, `GET /v1/sessions/{id}/decisions`;
- `GET /v1/metrics/summary`.

**Runtime (session-токен соответствующей сессии; admin допустим только там, где это описано в спеке):**

- `POST /v1/sessions/{id}/next-task`, `POST /v1/sessions/{id}/peek-next`;
- `GET/PUT /v1/sessions/{id}/context-manifest`;
- `POST /v1/sessions/{id}/context-events`;
- `POST /v1/sessions/{id}/context`;
- `GET /v1/leases/{lease_id}`;
- `POST /v1/leases/{lease_id}/{heartbeat,complete,fail,release}`.

**MCP (Streamable HTTP `/v1/mcp`, только session-токен):**

- `next_task`, `peek_next`, `renew_lease`, `complete_task`, `fail_task`, `release_task`, `get_context`, `report_usage`.

Точные имена полей, enum’ов, коды ошибок и HTTP-статусы — из `docs/API_MCP_SPEC.md`. Формат ошибок:

```json
{"error":{"code":"...","message":"...","retryable":false,"details":{},"request_id":"..."}}
```

Аутентификация: `Authorization: Bearer ...`; session-токен (`cb_sess_...`) хранить в БД только как SHA-256 hash; сырой токен показывается один раз при создании сессии. Admin-токен — из env. В production отсутствие/дефолтный `CB_ADMIN_TOKEN` должен быть ошибкой старта.

## 4. Критичные инварианты и правила

Это ядро проекта; реализуй их буквально.

### 4.1. Lease, задачи, конкурентность

- Статусы задачи: `blocked | ready | leased | verification_pending | done | failed | cancelled`.
- Статусы lease: `active | submitted | completed | failed | released | expired | revoked`.
- Не более одного открытого lease (`active`/`submitted`) на задачу; не более `per_session_max_leases` активных lease на сессию в пуле; не более `max_active_leases` активных lease в пуле.
- `attempts_started` увеличивается при создании lease; `fencing_token` монотонен на задачу и не переиспользуется; все мутации lease проверяют `lease_id + fencing_token + active/ownership`.
- Lease имеет TTL, `max_expires_at`, heartbeat; heartbeat не продлевает дальше `max_expires_at`; после истечения — `409 LEASE_EXPIRED`.
- Фоновый worker истекает активные lease по `expires_at`; при истечении lease задача получает `failures += 1` и становится `ready` (или `failed` при исчерпании `max_failures`); путь/локи освобождаются; контекст инвалидируется.
- `complete_task`:
  - `evidence`: обязательные evidence-типы из `verification.required_evidence` должны присутствовать со статусом `passed`; иначе `422 VERIFICATION_NOT_SATISFIED`, lease остаётся активным;
  - `external`/`manual`: lease → `submitted`, задача → `verification_pending`, создаётся запись verification, path-локи освобождаются; финальный status — только через `POST /v1/tasks/{id}/verifications`;
  - после `verification passed` задача → `done`, lease → `completed`; после `failed` — `failures += 1`, `ready` или `failed`.
- `fail_task`: `failures += 1`; `retry_scheduled = retry_requested && failures < max_failures`; иначе `failed`. `failure_class=mechanical` — предпочесть ту же сессию; `approach`/`context_lost` — по возможности другую сессию (`avoid_session_id`); `blocked_external`/`other` — нейтрально.
- `release_task`: `releases += 1`, `failures` не меняется; при `releases > max_releases_per_task` задача → `failed`.
- `cancel`: из любого нетерминального статуса; активный/поданный lease → `revoked`; path-локи освобождаются.
- Закрытие сессии: без `revoke_leases=true` при наличии активного lease → `409 SESSION_LEASE_ACTIVE`; при `true` активные lease → `revoked`, задачи → `ready` (увеличивая `releases`); lease в статусе `submitted` не отзывается.
- Зависимости: задача `ready` только если все зависимости `done`; при завершении задачи разблокировать зависимые; циклы и неизвестные зависимости — `422 VALIDATION_ERROR`.
- `write_scope` и path-локи: ключи — точные пути или префиксы с `/`; пересечение = равенство или префикс; две активные lease с пересекающимися write scope недопустимы. Если `write_scope` не задан — вывести из `context_needs` с `operation in (edit, create, delete)`.
- Идемпотентность runtime-операций: `Idempotency-Key` или `request_id` в теле. Если переданы оба и различаются — `400 INVALID_REQUEST`. Окно: 24 часа для lease-мутаций, 5 минут для `next_task`. Повтор с тем же ключом и телом возвращает сохранённый ответ; другое тело с тем же ключом — `409 IDEMPOTENCY_CONFLICT`. Для сериализации используй advisory lock/транзакцию; не сохраняй 5xx.
- Для выдачи lease в MVP допускается глобальный транзакционный advisory lock (как в TS: `pg_advisory_xact_lock(742001)`), но все операции должны быть в одной транзакции: выбор кандидата → проверка локов/лимитов → создание lease → обновление задачи → запись локов → decision log.

### 4.2. Контекст, версии, манифест

- Артефакт версионируется; версия = opaque hash/строка. При регистрации новой версии обновляется `current_version`, `size_tokens`, `trust`, при необходимости `acl`/`metadata`; повторная регистрация той же версии с другим содержимым/размером → `409 ARTIFACT_VERSION_CONFLICT`.
- Манифест сессии хранит записи `(artifact_id, version, state, position, tokens, cache_state, cache_confidence, ...)`; состояния: `in_context | seen | stale | unknown`; cache: `hot | warm | cold | unknown`.
- При планировании версия записи манифеста сверяется с `current_version`: несовпадение → `stale` независимо от заявленного state.
- `context_delta` (см. спеку): `already_available`, `must_read`, `must_refresh`, `should_read`, `optional`, `do_not_reload`, `estimated_new_context_tokens`, `estimated_cost_usd` (опционально). Артефакт с устаревшей версией не попадает в `already_available`.
- При любом закрытии lease (complete/fail/release/expire/revoke) инвалидируй записи манифеста сессии для артефактов из `write_scope` и `artifacts_touched`: `state=unknown`, `cache_state=cold`, `cache_confidence=0`; увеличивай `manifest_revision` только если записи реально изменились.
- `PUT /context-manifest` проверяет `base_revision` (иначе `409 MANIFEST_REVISION_CONFLICT`), заменяет записи. Session-токен не может выставлять source `gateway|hooks|sdk`; для `self_report` понижай confidence (множитель 0.5).
- `POST /context-events`: `artifacts_seen`, `artifact_evicted`, `usage`, `compaction`, `reset`; ревизия манифеста увеличивается на 1 за батч; usage увеличивает бюджет (`SUM(usage_records.cost_usd)`).
- `get_context`: full/excerpt/diff; проверка ACL сессии (пересечение `session.acl_subjects` и `artifact.acl`); если контент не хранится — `422 CONTENT_UNAVAILABLE`; поддержи `max_tokens` (≤32000), `focus`, `since_version`; если версия не указана — использовать версию из активного/поданного lease для этого артефакта (pinned version), иначе `current_version`.
- `report_usage` (MCP) / usage-события: принимай usage-поля (`uncached_input_tokens`, `cache_read_input_tokens`, `cache_write_input_tokens`, `output_tokens`), считай стоимость по тарифной таблице из конфига, обновляй бюджет/метрики. Дефолты тарифов — как в `.env.example` / TS-конфиге.

### 4.3. Планировщик задач

- `next_task` — long-poll до 25 секунд (default 25, max 25; `wait_seconds=0` — сразу). Клиентский таймаут должен быть больше 30 секунд; сервер должен уважать отмену `r.Context()`.
- Перед выдачей: проверить активность сессии; подписку на пулы; eligibility (`allowed_capabilities`, `allowed_models` как `provider/model` с `*`); capability задачи; зависимости; лимиты lease (per-session per-pool, pool max active); бюджет (hard limit → `no_task` с `SESSION_BUDGET_EXHAUSTED`); path-локи.
- Если сессия уже имеет активные lease и все запрошенные пулы(ы) достигли `per_session_max_leases` → `409 LEASE_LIMIT_REACHED` с `active_lease_ids` (это ошибка, а не `no_task`).
- Если пул отключён/не подходит → `no_task` с `POOL_DISABLED`/`NO_MATCHING_CAPABILITIES`; квоты пула → `POOL_QUOTA_REACHED`; нет готовых задач → `NO_READY_TASKS`; path-локи → `PATH_LOCKS_BLOCKED`; отсутствующий обязательный артефакт → `MISSING_REQUIRED_ARTIFACT`. При long-poll таймауте добавить `WAIT_TIMEOUT` к причинам.
- Кандидаты: через `artifact → tasks` индекс (задачи, чьи `context_needs` пересекаются с artifact_id из манифеста) + top-100 по priority/deadline/created; не перебирать все задачи на каждом запросе.
- **Scoring v0**: формула и компоненты как в `src/domain/scoring.ts`:
  - `p_success = clamp(0.6 + 0.28 * familiarity - 0.06 * failures, 0.1, 0.95)`;
  - `cost_add`, `cost_carry`, `cost_switch`, `cost_compute`, `cost_rework`, `risk_penalty`;
  - `score = value_effective * p_success / denominator`;
  - возраст/SLA: aging boost из пула; reason codes (`AFFINITY_HOT`, `AFFINITY_FRESH`, `LOW_DELTA`, `HIGH_VALUE`, `SLA_AT_RISK`, `SLA_AGING`, `SKILL_MATCH`, `TASK_CONTEXT_DRIFT`, `FALLBACK_PRIORITY`, `EXPLORATION`).
- **Locality gate:** если в манифесте есть записи, но ни один кандидат не имеет `already_available` или `must_refresh`, отключи context-scoring и выбери по priority/FIFO fallback с `FALLBACK_PRIORITY` + `LOCALITY_GATE_FALLBACK`. Если манифеста нет или `requiredCount == 0` — также fallback.
- При прочих равных учитывай `avoid_session_id` (сначала кандидаты без avoid; если таких нет — можно вернуться к avoided).
- В decision log пиши `decision_id`, `result` (`leased | no_task | preview`), `selected_task_id`, `lease_id`, `manifest_revision`, `policy`, `fallback`, `reason_codes`, top-3 кандидатов с `task_id`, `rank`, `chosen`, `score`, `fallback`, `reason_codes`, `components`.
- `peek_next` не создаёт lease, не меняет состояние; логирует решение с `result=preview`, `chosen=false`.
- `next_task` возвращает `lease`, `task` (TaskPacket), `context_delta`, `budget`, `reason_codes`, `decision_id`.
- **Компактный model-visible payload:** MCP-инструмент `next_task` должен возвращать короткий `content.text` (как `src/domain/render.ts`: задача, lease/fencing/expiry, goal, acceptance, already available/must read/must refresh/should/optional, инструкция завершения) и полный `structuredContent` для harness. Не дублируй весь JSON в тексте модели.
- `get_context`/`complete_task`/`fail_task`/`release_task`/`renew_lease`/`report_usage` — по спеке; ошибки в MCP-режиме возвращать как tool error (`isError: true`), текст должен содержать код и понятное действие.

### 4.4. Метрики

- `GET /v1/metrics/summary?from=&to=&pool_id=&verification_assurance=`:
  - `verified_tasks`, `total_cost_usd`, `cost_per_verified_task_usd` (CVT),
  - `pass_rate`, `rework_rate`,
  - `p95_wait_seconds` (по `leases.wait_ms` завершённых verified-задач),
  - токены по категориям, `tokens_per_verified_task`,
  - `by_assurance[]`, `fairness_groups[]`,
  - `stale_context_incidents: 0`, `conflict_incidents: 0` (MVP-заглушки, но не ломай контракт).
- CVT считается только по задачам `done`; стоимость — по `usage_records` (сумма cost_usd).

## 5. Что не входит в этот объём

Не реализуй в первой итерации:

- UI/дашборд;
- batch-планировщик (min-cost flow/CP-SAT), ML/bandit, handoff/retire, prefetch;
- коннекторы Jira/Linear/GitHub/Sentry, вебхуки;
- multi-tenant OAuth/SSO, отдельные роли verifier/ingest (в MVP верификацию делает admin);
- перенос `eval/` и `pilot/` на Go — они могут остаться в TypeScript и вызывать Go-сервер по REST/MCP;
- Kafka/Redis/Temporal.

## 6. Тесты и критерии приёмки

Тебе нужно портировать/написать тесты, покрывающие поведение TS-реализации:

- unit: `contextDelta`, `scoreTask`, locality gate, path-lock overlap, версии/манифест;
- integration HTTP (на реальном PostgreSQL, отдельная тестовая БД через `TEST_DATABASE_URL`, например `context_broker_go_test`; каждый тест очищает таблицы):
  - hot-context задача выигрывает у более приоритетной холодной;
  - locality gate: без affinity выбирается priority, reason codes `FALLBACK_PRIORITY` + `LOCALITY_GATE_FALLBACK`;
  - long-poll: задача появляется во время ожидания → lease; иначе `no_task` + `WAIT_TIMEOUT`; `wait_seconds=0` — сразу;
  - path-локи: пересекающиеся `write_scope` не выдаются параллельно; после release второй агент получает задачу;
  - `must_refresh` для устаревшего манифеста; инвалидация write scope после completion; `manifest_revision`;
  - idempotent replay `next_task` и `complete_task`; `IDEMPOTENCY_CONFLICT`;
  - `complete_task` без evidence → `422 VERIFICATION_NOT_SATISFIED`, lease остаётся активным;
  - heartbeat и cap `max_expires_at`; fencing mismatch; expiry worker + `LEASE_EXPIRED`; late complete отклоняется; новая попытка получает новый `fencing_token`;
  - fail mechanical → retry same session; fail approach → retry other session; исчерпание `max_failures` → failed;
  - release: не увеличивает failures; `releases > max_releases_per_task` → failed;
  - external verification: submitted lease не блокирует новую задачу; passed → done; failed → ready/failed; повторная верификация → `VERIFICATION_NOT_PENDING`;
  - session close: `SESSION_LEASE_ACTIVE` без revoke; revoke → lease revoked, task ready; closed session → `SESSION_CLOSED`;
  - auth/ACL/tenant isolation, hard budget, dependencies/cycles, context full/excerpt/diff and pinned-version behavior;
  - MCP: инструменты через реальный Streamable HTTP-клиент (Go SDK или JSON-RPC), `tools/list`, `next_task` → `get_context` → `complete_task`, replay, invalid input, отказ без session-токена/admin-токена;
- `go test -race ./...`; `go vet ./...`; `gofmt` чистый; `go build ./...`.

Добавь `go/README.md`: env, запуск Postgres (можно использовать корневой `docker compose up -d db`), миграции, `go run ./cmd/context-broker`, тесты, smoke, известные отличия от TS. Добавь `Makefile` с целями `run`, `build`, `test`, `migrate`, `smoke` (по желанию — `cmd/cb-smoke`, который поднимает сервер, создаёт артефакт/пул/задачу/сессию через REST и вызывает MCP как реальный клиент).

## 7. Как работать

1. Сначала прочитай документы и ключевые TS-файлы: `src/domain/scoring.ts`, `src/domain/render.ts`, `src/services/scheduler.ts`, `src/services/leases.ts`, `src/services/lease-core.ts`, `src/services/sessions.ts`, `src/http/app.ts`, `src/mcp/server.ts`, `tests/`.
2. Составь короткий план файлов и этапов (не жди подтверждения, если нет блокеров).
3. Реализуй вертикальными срезами: config/db/migrations → auth/errors → pools/tasks/artifacts → sessions/manifest → scheduler → leases/verification → metrics/decisions → MCP → тесты → README/Makefile.
4. После каждого этапа запускай `go test ./...`; в конце — `go test -race ./...`, `go vet ./...`, `gofmt -w .`, `go build ./...`.
5. Не оставляй `TODO`, пустых обработчиков и заглушек, которые ломают контракт. Не отключай тесты, не подменяй проверки «зелёными» заглушками.
6. Не меняй файлы вне `go/` без необходимости. Если для запуска тестов нужен Postgres — используй существующий `docker-compose.yml` (порт 54329) и отдельную БД; не удаляй данные dev/test БД.
7. В финальном ответе укажи: что реализовано, как запускать, какие команды проверки прошли, какие отклонения/ограничения остались, и какие пункты спеки не покрыты (если есть).

## 8. Definition of Done

- [ ] `go/` собирается: `go build ./...`, `go vet ./...`, `go test -race ./...` — зелёные.
- [ ] Все REST-эндпоинты и 8 MCP-инструментов из спеки реализованы и возвращают корректные коды/ошибки.
- [ ] Lease/fencing/expiry/idempotency/path-lock инварианты покрыты интеграционными тестами.
- [ ] `context_delta`, версии, инвалидация манифеста, locality gate, scoring v0 и compact text-рендер соответствуют TS-эталону/спеке.
- [ ] MCP-интеграция проверена реальным клиентом по Streamable HTTP.
- [ ] Есть `go/README.md` и Makefile/команды запуска; описаны отличия от TS-реализации.
- [ ] Нет зависимости от Node/TS в рантайме Go-сервера.
