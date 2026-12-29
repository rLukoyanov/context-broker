# Context Broker — Go implementation (MVP)

Go-реализация Context Broker: брокер pull-задач для AI-агентов, который выдаёт агенту следующую задачу с учётом уже загруженного в его контекст, удерживает lease с fencing-токеном, проверяет evidence и считает метрики (стоимость, pass rate, rework rate, p50/p95 ожидания). Контракт полностью совпадает с TypeScript-эталоном из `../src`, документацией `../docs/API_MCP_SPEC.md`, `../docs/PRD.md` и тестами `../tests`. Сверх базового MVP в Go добавлены адаптеры задач (HTTP push-эндпоинты и настраиваемые HTTP pull-поллеры, раздел 2.9) V1 hooks/gateway адаптер телеметрии с отдельным ingest-токеном (раздел 2.10) граф кода с автопрофилем `context_needs` (раздел 2.11) shadow/baseline политики (раздел 2.12), отчёт эксперимента (2.13) автоматическое A/B-разбиение с guardrail-порогами (2.14), batch-планировщик (2.15), встроенный dashboard (2.16; метрики + управление адаптерами) и handoff/retire с версионируемыми пакетами состояния сессии (2.17).

Go-сервис самодостаточен: для работы нужны только бинарник и PostgreSQL. Node.js/TypeScript в рантайме не используются.

---

## 1. Быстрый старт

```bash
# 1. PostgreSQL (корневой docker compose, порт 54329)
docker compose up -d db

# 2. Всё из каталога go/
cd go
make migrate                 # применить встроенные миграции (или CB_AUTO_MIGRATE=true по умолчанию)
make run                     # http://127.0.0.1:8787, MCP: http://127.0.0.1:8787/v1/mcp
make mcp                     # отдельный MCP-сервер: http://127.0.0.1:8788/v1/mcp (и /mcp)
# адаптеры: HTTP push работает сразу (POST /v1/adapters/http/tasks),
# pull-адаптеры включаются через CB_ADAPTERS_FILE=adapters.json make run

# Проверки
make test                    # go test -race -count=1 ./...
make vet
make smoke                   # in-process сервер + реальный MCP-клиент, полный цикл
make results                 # тесты, покрытие, report.json и графики в ../results
```

Запуск без Makefile:

```bash
cd go
DATABASE_URL=postgres://context_broker:context_broker@localhost:54329/context_broker \
CB_ADMIN_TOKEN=cb_adm_dev_token_change_me \
go run ./cmd/context-broker
```

Переменные окружения (те же имена и дефолты, что в TS-версии):

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `NODE_ENV` | `development` | В `production` требует непустой и не dev `CB_ADMIN_TOKEN` |
| `HOST` / `PORT` | `127.0.0.1` / `8787` | Адрес комбинированного REST+MCP сервера |
| `MCP_HOST` / `MCP_PORT` | `HOST` / `8788` | Адрес отдельного MCP-сервера (`cmd/cb-mcp`, транспорт `http`) |
| `MCP_TRANSPORT` | `http` | Транспорт `cmd/cb-mcp` по умолчанию: `http` или `stdio` (переопределяется флагом `-transport`) |
| `CB_SESSION_TOKEN` / `CB_MCP_TOKEN` | — | Session-токен для stdio-транспорта `cmd/cb-mcp` (альтернатива флагу `-token`) |
| `DATABASE_URL` | `postgres://context_broker:context_broker@localhost:54329/context_broker` | PostgreSQL |
| `CB_ADMIN_TOKEN` | `cb_adm_dev_token_change_me` (в dev) | Bearer-токен control plane |
| `CB_INGEST_TOKEN` | — | Опциональный V1 ingest-токен (`cb_ing_...`): только телеметрия (hooks-адаптер, manifest/context-events); не может брать задачи и менять lease |
| `CB_WORKSPACE_ID` | `ws_default` | Рабочее пространство MVP (одно на инстанс) |
| `CB_AUTO_MIGRATE` | `true` | Применять миграции при старте, если не `false` |
| `LEASE_SWEEP_INTERVAL_MS` | `5000` | Период фонового sweeper истёкших lease |
| `CB_EXPECTED_TURNS` | `6` | Оценка числа будущих ходов для carry-cost |
| `CB_EXPECTED_OUTPUT_TOKENS` | `2500` | Базовая оценка output-токенов для scoring |
| `CB_REFRESH_TOKEN_CAP` | `400` | Максимум токенов на refresh устаревшего артефакта |
| `CB_PRICE_INPUT_PER_MTOK` | `3.0` | $/1M uncached input |
| `CB_PRICE_OUTPUT_PER_MTOK` | `15.0` | $/1M output |
| `CB_PRICE_CACHE_READ_PER_MTOK` | `0.3` | $/1M cache read |
| `CB_PRICE_CACHE_WRITE_PER_MTOK` | `3.75` | $/1M cache write |
| `CB_EXPERIMENT_CONFIG` | — | JSON-конфиг автоматического A/B-эксперимента (`scheduler_policy="auto"`) и guardrail-порогов (раздел 2.14) |
| `CB_LEARNED_PSUCCESS` | `off` | `off` или `blend`: эмпирическая модель p_success (FR-59, раздел 2.3.1) |
| `CB_LEARNED_PSUCCESS_PRIOR` | `8` | Сила сглаживания к rule-based prior (beta-binomial) |
| `CB_LEARNED_PSUCCESS_MIN_SAMPLES` | `10` | Минимум исторических исходов в bucket, чтобы blend применялся |
| `CB_ADAPTERS_FILE` | — | Путь к JSON-файлу с pull-адаптерами (см. `adapters.example.json` и раздел 2.9) |
| `CB_ADAPTERS_JSON` | — | Inline JSON с pull-адаптерами; имеет приоритет над `CB_ADAPTERS_FILE` |
| `CB_ALLOWED_HOSTS`, `CB_ALLOWED_ORIGINS` | — | Загружаются в конфиг; в MVP не применяются (см. отличия) |

Сессии создаются через `POST /v1/sessions` и получают одноразовый токен `cb_sess_...`; в БД хранится только его SHA-256. Runtime-эндпоинты и MCP принимают session-токен (и, где разрешено спекой, admin-токен); control plane — только admin.

---

## 2. Как это работает и почему именно так

### 2.1. Компоненты

```text
cmd/context-broker     точка входа: конфиг, пул БД, миграции, HTTP-сервер, lease sweeper, graceful shutdown
cmd/cb-migrate         только применение миграций
cmd/cb-smoke           in-process сервер + реальный MCP-клиент (дымовой прогон)
cmd/cb-mcp             отдельный MCP-сервер: Streamable HTTP (:8788) или stdio для локальных MCP-клиентов
cmd/cb-report          демо-сценарий → results/report.json + SVG/PNG графики
migrations/            SQL схемы (//go:embed), раннер в internal/db
internal/domain        чистые правила: типы/JSON-view, path-locks, context delta, scoring v0, compact-рендер
internal/service       прикладной слой и транзакции: пулы, задачи, артефакты, сессии/манифест,
                       планировщик, lease/верификация, решения, usage, метрики, идемпотентность,
                       upsert внешних задач (UpsertExternalTask / CancelExternalTask),
                       hooks/gateway телеметрия (ProcessHooks), code graph storage/профилирование
internal/adapters      адаптеры задач: конфиг pull-адаптеров, HTTP-поллер с field_map/defaults и коннекторами GitHub/Jira/Linear/Sentry, Manager
internal/codegraph     чистый анализатор кода: импорты Go/Python/JS/TS, test links, git co-change, Profile()
internal/httpapi       REST /v1, auth (admin/session/ingest), строгая валидация JSON, ошибки,
                       MCP Streamable HTTP /v1/mcp, HTTP push-адаптер /v1/adapters/http/*,
                       hooks-адаптер /v1/adapters/hooks/{sessionId}, code-graph API /v1/code-graph/*,
                       профилирование /v1/tasks/{id}/profile и статус /v1/adapters
internal/notify        in-process notifier для long-poll next_task
internal/config        env-конфиг
internal/db            pgxpool, WithTx, embed-миграции с таблицей schema_migrations
```

Зависимости: `github.com/jackc/pgx/v5` (pgxpool, без ORM), официальный MCP SDK `github.com/modelcontextprotocol/go-sdk` v1.9.1, стандартная библиотека. HTTP-роутер — `net/http` ServeMux с method+path patterns (Go 1.22+).

Почему так:
- **Чистое ядро (`domain`) без БД и HTTP.** Scoring, context delta и path-lock — это бизнес-правила, которые должны быть одинаково понятны и легко тестируемы. `now` передаётся параметром, поэтому unit-тесты детерминированы. Сервисный слой отвечает за транзакции и состояние, HTTP — только за транспорт/валидацию/коды ошибок.
- **Сервис, а не «толстые хендлеры».** REST и MCP вызывают одни и те же методы `service.Service`, поэтому инварианты lease/fencing/idempotency не дублируются.
- **Один глобальный advisory lock планировщика (`pg_advisory_xact_lock(742001)`).** В MVP это самый простой способ сделать «выбор кандидата → проверку лимитов/локов → обновление задачи → создание lease → запись resource_locks → decision log» атомарным. Это сознательный компромисс: при росте нагрузки его можно заменить на партиционирование по пулу/задаче или SKIP LOCKED-очередь, не меняя контракт.
- **`notify.Notifier` вместо polling БД.** `next_task` с `wait_seconds > 0` ждёт на канале до 250 мс за итерацию; создание/освобождение задач и lease будят ожидающих. Между пробуждениями транзакция не держится, поэтому long-poll не блокирует соединения и корректно завершается по `r.Context()`.

### 2.2. Жизненный цикл задачи и lease

```text
blocked ──(все зависимости done)──▶ ready ──next_task──▶ leased
                                          ▲                 │
                                          │            complete (evidence, checks passed) ──▶ done
                                          │            complete (external/manual) ──▶ verification_pending ──verify passed──▶ done
                                          │                 │                                      └─verify failed──▶ ready | failed
                                          ├─ fail (failures < max) / release (releases <= max) / expire
                                          └─ fail (max_failures) / release (max_releases) ──▶ failed
любой нетерминальный ──cancel──▶ cancelled
```

Статусы lease: `active | submitted | completed | failed | released | expired | revoked`.

Ключевые инварианты и причины:
- **Один открытый lease на задачу** (`active`/`submitted`) — гарантируется partial unique index в БД. `attempts_started` и `fencing_seq` растут при выдаче; `fencing_token` монотонен и не переиспользуется. Любая мутация lease проверяет владельца (для session-токена) и точное совпадение `fencing_token`, иначе `409 FENCING_TOKEN_MISMATCH`; неактивный lease даёт `LEASE_EXPIRED`/`LEASE_REVOKED`/`LEASE_NOT_ACTIVE`.
- **TTL и `max_expires_at`.** Heartbeat (`renew_lease`) продлевает `expires_at` до `min(now + extend, max_expires_at)` и никогда не укорачивает. `expires_at <= now` приводит к `409 LEASE_EXPIRED`; ленивое истечение и фоновый sweeper переводят lease в `expired`, увеличивают `failures`, освобождают path-локи, инвалидируют манифест и возвращают задачу в `ready` (или `failed` при исчерпании `max_failures`). Sweeper берёт пачки по 50 через `FOR UPDATE SKIP LOCKED`, поэтому допускает несколько инстансов.
- **Завершение (`complete`).**
  - `verification.mode=evidence`: каждый тип из `required_evidence` должен иметь check со статусом `passed`; иначе `422 VERIFICATION_NOT_SATISFIED` с `missing_evidence`/`failed_checks`, а lease остаётся `active`. Это защищает от «закрытия задачи без доказательств» и не тратит попытку.
  - `external`/`manual`: lease → `submitted`, задача → `verification_pending`, создаётся pending-запись `verifications`; path-локи освобождаются сразу, submitted lease не занимает `per_session_max_leases`. Финализирует только admin через `POST /v1/tasks/{id}/verifications`: `passed` → lease `completed`, задача `done`, разблокировка зависимых; `failed` → lease `failed`, `failures += 1`, задача `ready` или `failed` (`VERIFICATION_FAILED`).
  - После закрытия lease инвалидируются записи манифеста для `write_scope` задачи и `artifacts_touched`: `state=unknown`, `cache_state=cold`, `cache_confidence=0`; `manifest_revision` увеличивается только если записи реально изменились. Причина: агент мог изменить файл, и старый кэш контекста больше нельзя считать горячим.
- **Ошибка (`fail`).** `failures += 1`, `retry_scheduled = retry_requested && failures < max_failures`. Класс ошибки влияет на выбор ретрая: `mechanical` — предпочесть ту же сессию (`RETRY_SAME_SESSION`), `approach`/`context_lost` — выставить `avoid_session_id` и предпочесть другую сессию (`RETRY_OTHER_SESSION`), остальные — нейтрально. Планировщик сначала рассматривает кандидатов без `avoid`, и только если таких нет — avoided-кандидатов.
- **Release.** Не увеличивает `failures`, но увеличивает `releases`; при `releases > max_releases_per_task` задача становится `failed` (`TOO_MANY_RELEASES`). Release — это «вернуть задачу, не провалив её» (например, кончился бюджет).
- **Cancel.** Из любого нетерминального статуса отзывает `active` и `submitted` lease, освобождает локи и переводит задачу в `cancelled`. Терминальную задачу отменить нельзя (`409 TASK_NOT_CANCELLABLE`).
- **Закрытие сессии.** При активных lease без `revoke_leases=true` — `409 SESSION_LEASE_ACTIVE`; с `revoke_leases=true` активные lease отзываются (`revoked`), задачи возвращаются в `ready`, `releases += 1` (или `failed` при превышении лимита). `submitted` lease не отзываются — они ждут верификации.
- **Зависимости.** Задача `ready` только когда все `task_dependencies` в `done`; после завершения задачи зависимые `blocked` задачи становятся `ready`. Неизвестные зависимости и циклы (рекурсивный CTE) отклоняются `422 VALIDATION_ERROR`.
- **Идемпотентность.** `Idempotency-Key` (header) или `request_id` (body); если оба заданы и различаются — `400 INVALID_REQUEST`. Lease-мутации хранят ответ 24 часа, `next_task` — 5 минут. Ключ + маршрут + scope сериализуются session-level advisory lock на отдельном соединении из **отдельного lock-пула** (`idempotencyPool`, до 32 соединений), а не из основного пула БД: иначе при числе одновременных идемпотентных запросов ≥ размера пула все соединения занимали бы ожидающие lock, а держатели lock не могли бы получить соединение под транзакцию `fn()` (взаимная блокировка). Повтор с тем же хэшем тела возвращает сохранённый ответ, другое тело → `409 IDEMPOTENCY_CONFLICT`. 5xx не сохраняются. Для `next_task` хэш включает `wait_seconds` и `pool_ids`, для lease-мутаций — тело без `request_id`.

### 2.3. Планировщик `next_task` (`internal/service/scheduler.go`)

1. **Проверка доступа и сессии.** Session-токен может запрашивать только свою сессию. Закрытая/неактивная сессия → `409 SESSION_CLOSED`. Запрошенные пулы должны быть в `session.pool_ids`, иначе `403`.
2. **Eligibility пулов.** Пул включён и подходит агенту по `allowed_capabilities` (все capability пула есть у агента) и `allowed_models` (glob по `provider/model`, `*` — любой). Если ни одного пула нет: `no_task` с `POOL_DISABLED` (все выключены) или `NO_MATCHING_CAPABILITIES`, `waitable=false`.
3. **Лимиты.** Если у сессии уже есть активные lease и все пригодные пулы достигли `per_session_max_leases` → `409 LEASE_LIMIT_REACHED` с `active_lease_ids` (это ошибка, а не пустой ответ). Если лимит `max_active_leases` пула/сессии исчерпан → `no_task` `POOL_QUOTA_REACHED`, `waitable=true`.
4. **Бюджет.** При `hard_limit` и `spent_usd >= limit_usd` → `no_task` `SESSION_BUDGET_EXHAUSTED`, `waitable=false`. `spent_usd` — сумма `usage_records.cost_usd` по сессии.
5. **Кандидаты.** Один SQL-запрос: топ-100 задач с `context_needs`, пересекающимися с `artifact_id` из манифеста, плюс топ-100 по `priority DESC, deadline_at ASC, created_at ASC`, `UNION` + `DISTINCT ON (id)`. Это позволяет не сканировать весь пул и одновременно не потерять приоритетные задачи.
6. **Фильтры кандидата:** capability задачи ⊆ capability агента; пересечение `write_scope` с активными `resource_locks` (ключи равны или один — префикс другого с `/`); `must`-артефакт существует. При пустом результате причины: `PATH_LOCKS_BLOCKED`, `MISSING_REQUIRED_ARTIFACT`, `NO_MATCHING_CAPABILITIES`, иначе `NO_READY_TASKS`; `waitable=true`.
7. **Context delta** (`domain.BuildContextDelta`): для каждого need (сортировка `must → should → may`) ищется артефакт по id/ref. Артефакт в манифесте с актуальной версией и `state=in_context` → `already_available` + `do_not_reload`; версия в манифесте устарела → `must_refresh` (для `must/should`, токены `min(size_tokens, refresh_token_cap)`) или `optional` (для `may`); иначе `must_read` / `should_read` / `optional`. Считаются `estimated_new_context_tokens`, `estimated_cost_usd`, `familiarity` и `pinned_artifacts` (id@current_version).
8. **Locality gate.** Если в манифесте есть записи, но ни у одного кандидата нет `already_available` или `must_refresh`, context-scoring отключается: все кандидаты оцениваются по priority (+aging boost) с кодами `FALLBACK_PRIORITY` и `LOCALITY_GATE_FALLBACK`. Причина: без реальной возможности переиспользовать контекст «экономика контекста» не имеет смысла, а обычная очередь по приоритету предсказуемее и дешевле. Если манифест пуст или `requiredCount == 0`, тоже используется fallback.
9. **Scoring v0** (`domain.ScoreTask`):
   ```
   p_success  = clamp(0.6 + 0.28*familiarity - 0.06*failures, 0.1, 0.95)
   value_eff  = max(value,1) * (1 + clamp(agingBoost/100, 0, 1))
   cost_add   = newTokens * inputPrice / 1e6
   cost_carry = newTokens * expectedTurns * cacheReadPrice / 1e6
   cost_compute = (expectedOutputTokens + round(newTokens*0.25)) * outputPrice / 1e6
   cost_rework  = (1 - p_success) * (cost_compute + cost_add)
   risk_penalty = 0.002 + 0.001*failures + (0.001 if profileDrift)
   score = value_eff * p_success / max(cost_add + cost_carry + cost_switch + cost_compute + cost_rework + risk_penalty, 1e-9)
   ```
   `agingBoost = pool.sla.aging_boost_per_minute * минуты_с_создания`. Reason codes: `AFFINITY_HOT`, `AFFINITY_FRESH`, `LOW_DELTA` (≤4000 токенов), `SKILL_MATCH` (p_success ≥0.75), `TASK_CONTEXT_DRIFT`, `HIGH_VALUE`, `SLA_AT_RISK` (дедлайн ≤2ч), `SLA_AGING`, `FALLBACK_PRIORITY`, `LOCALITY_GATE_FALLBACK`.
10. **Сортировка и выбор.** Кандидаты без `avoid_session_id` сортируются отдельно от avoided; выбирается лучший из non-avoided, при отсутствии — лучший из avoided. Внутри: `score DESC`, `priority DESC`, `deadline_at ASC (null last)`, `created_at ASC`, `id ASC`. В `decision.candidates` пишутся топ-3 с `task_id`, `rank`, `chosen`, `score`, `fallback`, `reason_codes`, `components`.
11. **Выдача lease** одной транзакцией: обновление задачи (`leased`, `attempts_started+1`, `fencing_seq+1`, `revision+1`, `avoid_group=NULL`), вставка lease (`expires_at = now + lease_ttl_seconds`, `max_expires_at = now + lease_max_seconds`, `pinned_artifacts`, `wait_ms`), вставка `resource_locks` по `write_scope` (если `write_scope` не задан — выводится из `context_needs` с `operation in edit/create/delete` по ref/id артефакта), запись decision `result=leased`.
12. **Long-poll.** Если задача не выдана и причина `waitable`, `next_task` ждёт до `wait_seconds` (default 25, max 25, 0 — сразу), периодически просыпаясь до 250 мс; после таймаута пишет decision `no_task` с `WAIT_TIMEOUT` + базовыми причинами. Ответ всегда `200` с `result: "no_task"`, `retry_after_ms: 5000`.
13. **`peek_next`** выполняет ту же оценку под тем же advisory lock, но ничего не меняет и пишет decision `result=preview` с `chosen=false`.

#### 2.3.1. Эмпирическая модель `p_success` (FR-59)

По умолчанию scoring v0 использует правило `p_success = clamp(0.6 + 0.28*familiarity - 0.06*failures, 0.1, 0.95)`. Дополнительно можно включить безопасный blend с историей исходов задач:

```bash
export CB_LEARNED_PSUCCESS=blend           # off (default) | blend
export CB_LEARNED_PSUCCESS_PRIOR=8         # сила сглаживания к правилу
export CB_LEARNED_PSUCCESS_MIN_SAMPLES=10  # минимум исходов в bucket
```

Как устроено:
- **Bucket.** История группируется по `(pool_id, provider/model агента, размер context_needs)`; размер контекста — `none` (0), `small` (1–2), `large` (3+). Модель намеренно маленькая и объяснимая: для каждого bucket видны `successes`, `trials` и `empirical_success_rate`.
- **Исходы.** Для каждой терминальной задачи (`done` — успех, `failed` — провал) берётся сессия её последнего `completed`/`failed` lease; повторные попытки не раздувают выборку.
- **Blend.** Если в bucket набралось `trials >= min_samples`, для не-fallback кандидатов считается
  `p_success = (successes + prior * p_rule) / (trials + prior)` (beta-binomial сжатие к правилу), результат ограничивается `[0.05, 0.98]`, а в `reason_codes` добавляется `LEARNED_PSUCCESS`. `p_success`, `cost_rework_usd` и `score` в decision log пересчитываются с учётом blend. Если история хуже правила — score снижается; модель не является односторонним бонусом.
- **Безопасность.** Fallback-ранжирование (baseline/shadow, locality gate, пустой манифест, задача без обязательного контекста) модель не использует. При `off` (default) поведение scoring v0 и существующих тестов не меняется.
- **Наблюдение.** `GET /v1/metrics/p-success-model` (admin, опционально `?pool_id=...`) возвращает `mode`, `prior_strength`, `min_samples` и `buckets[]`: `pool_id`, `model`, `context_bucket`, `successes`, `trials`, `empirical_success_rate`, `eligible` (`trials >= min_samples`). Эндпоинт работает и при `mode=off`, чтобы сначала оценить объём данных.

Ограничения: это bucket-эмпирика с байесовским сглаживанием, а не обученный ranked model/contextual bandit; исследования (exploration) и per-task features (familiarity, cache confidence, write scope, SLA) в модель не входят; при малом числе исходов (< `min_samples`) действует чистое правило. Для безопасного включения рекомендуется сначала сравнить `GET /v1/metrics/p-success-model` и shadow/A/B-метрики.

### 2.4. Контекст, артефакты и манифест

- Артефакт имеет `ref`, `kind`, `current_version`, `size_tokens`, `acl`, `trust`, `metadata`. Версии хранятся в `artifact_versions` (content/content_uri/content_type/trust). Повторная регистрация той же версии с тем же содержимым/размером идемпотентна; с другим содержимым/метаданными → `409 ARTIFACT_VERSION_CONFLICT`; новая версия обновляет `current_version`, `size_tokens`, `trust`, опционально `acl`/`metadata`, `revision+1`.
- Манифест сессии (`session_manifest_entries`) — карта «что уже в контексте агента»: `(artifact_id, version, state, position, tokens, cache_state, cache_confidence, last_turn, last_read_at)`.
- `PUT /context-manifest` требует актуальный `base_revision` (иначе `409 MANIFEST_REVISION_CONFLICT`), заменяет записи, увеличивает `manifest_revision` на 1. Session-токен не может выставить source `gateway|hooks|sdk` (`403`). `self_report` домножает `cache_confidence` на 0.5 — self-report менее достоверен.
- `POST /context-events`: `artifacts_seen` (upsert `in_context`, confidence 0.6 для admin / 0.4 для session), `artifact_evicted` (`seen/cold`), `compaction` (всё кроме `retained_artifact_ids` → `unknown/cold`), `reset` (всё `unknown/cold`, `used_tokens=0`), `usage` (запись в `usage_records`; admin-события получают source `hooks`, session — `context_events`). За батч `manifest_revision += 1`.
- `MCP report_usage` принимает `usage`, `artifacts_read`, `compaction`, `context_reset`; источник — `tools` при `telemetry_mode=tools`, иначе `self_report`. Без хотя бы одного из этих полей — `422 VALIDATION_ERROR`.
- `POST /sessions/{id}/context` (`get_context`): выборка артефакта по `artifact_id` или `ref` с проверкой ACL (пересечение `session.acl_subjects` и `artifact.acl`; иначе `404`, не раскрываем существование). Если версия не указана — берётся версия из самого свежего `active`/`submitted` lease этой сессии (pinned), иначе `current_version`. Режимы: `full`, `excerpt` (поиск `focus`, окно `max_tokens*4` символов), `diff` (унифицированный diff строк с контекстом 2, требуется `since_version`). Без сохранённого контента — `422 CONTENT_UNAVAILABLE`. `max_tokens` ≤ 32000, усечение отражается в `truncated`.

#### 2.4.1. Префетчинг контекста (`GET /v1/sessions/{sessionId}/prefetch`)

Пока у сессии активен текущий lease, агент/харнесс может заранее прогреть контекст для следующей задачи. Эндпоинт возвращает read-only план: какие ready-задачи вероятнее всего будут выданы после завершения текущей и какие артефакты для них нужно прочитать или обновить.

```bash
curl "http://127.0.0.1:8787/v1/sessions/$SID/prefetch?limit=3" \
  -H "Authorization: Bearer $SESSION_TOKEN"
```

```json
{
  "generated_at": "2026-12-28T16:45:00Z",
  "session_id": "sess_a",
  "scheduler_policy": "context",
  "manifest_revision": 1,
  "result": "plan",
  "upcoming": [
    {
      "task_id": "task_hot", "title": "Fix foo tests", "pool_id": "pool_backend",
      "score": 20.0, "fallback": false,
      "reason_codes": ["HIGH_VALUE", "AFFINITY_HOT", "LOW_DELTA"],
      "estimated_new_context_tokens": 0, "estimated_cost_usd": 0,
      "context_delta": {"already_available": [{"artifact_id": "art_foo", "ref": "repo://shop/foo.go", "version": "v1"}], "...": "..."}
    },
    {
      "task_id": "task_cold", "title": "Billing retry", "pool_id": "pool_backend",
      "score": 5.42, "fallback": false, "reason_codes": [],
      "estimated_new_context_tokens": 5000, "estimated_cost_usd": 0.015,
      "context_delta": {"must_read": [{"artifact_id": "art_bar", "ref": "repo://shop/bar.go", "version": "v1", "tokens": 5000}], "...": "..."}
    }
  ],
  "prefetch": [
    {
      "artifact_id": "art_bar", "ref": "repo://shop/bar.go", "version": "v1",
      "action": "read", "necessity": "must", "tokens": 5000,
      "reason": "Required context", "for_task_ids": ["task_cold"]
    }
  ]
}
```

Как работает:
- Используется тот же evaluation/scoring, что в `next_task` (context delta, locality gate, scoring v0), но в **planning-режиме**: лимит одновременных lease сессии/пула не блокирует план (текущая задача завершится и освободит слот), а path-локи, удерживаемые **этой же** сессией, игнорируются — иначе задача, трогающая тот же файл, что и текущая, никогда не попала бы в префетч. Локи других сессий, budget hard limit, capability и `missing_must` учитываются как обычно.
- `limit` (1..10, default 3) ограничивает число `upcoming`-задач; `prefetch` — объединение по ним: `must_read` → `action=read, necessity=must`, `should_read` → `read/should`, `must_refresh` → `refresh` с `from_version`/`version` (дубликаты `artifact_id+version+action` склеиваются, `for_task_ids` перечисляет задачи; при конфликте necessity побеждает `must`). Уже доступные артефакты (`already_available`) в префетч не попадают.
- **Preview only:** lease не создаётся, задачи остаются `ready`, decision log не пишется, `manifest_revision` не меняется. Если подходящих задач нет — `result: "no_task"` с `reason_codes` (`NO_READY_TASKS`, `POOL_QUOTA_REACHED`, ...).
- Доступ — токен сессии или admin. Закрытая сессия → `409 SESSION_CLOSED`.

Ограничения: это рекомендация, а не резервирование задач/артефактов; prefetch не учитывает будущие изменения манифеста после завершения текущей задачи и не планирует серию дальше `limit` задач.

### 2.5. Метрики

`GET /v1/metrics/summary?from=&to=&pool_id=&verification_assurance=` (admin):
- `verified_tasks` — задачи `done` с `completed_at` в `[from,to)` (и фильтром по пулу/assurance);
- `total_cost_usd` — сумма `usage_records.cost_usd` по этим задачам; `cost_per_verified_task_usd = total / verified_tasks`;
- `pass_rate = verified / (verified + failed)`, где failed — задачи `failed` с `failed_at` в окне;
- `rework_rate` — доля verified-задач с `attempts_started > 1`;
- `p95_wait_seconds` — p95 по `leases.wait_ms` этих задач;
- `tokens` по категориям, `tokens_per_verified_task`;
- `by_assurance[]`, `fairness_groups[]` (по `pools.fairness_group`, `unassigned` если null);
- `stale_context_incidents: 0`, `conflict_incidents: 0` — MVP-заглушки для совместимости контракта.

Стоимость usage считается по тарифной таблице: `(uncached*input + cache_read*cacheRead + cache_write*cacheWrite + output*outputPrice)/1e6`, округление до 6 знаков.

### 2.6. REST API

Все ошибки — в формате `{"error":{"code","message","retryable","details"?,"request_id"}}`; заголовок `X-Request-Id` генерируется или пробрасывается. Тела запросов валидируются строго (неизвестные поля → `422 VALIDATION_ERROR`, битый JSON → `400 INVALID_REQUEST`, тело >2MB → `413`).

| Метод и путь | Доступ | Назначение |
|---|---|---|
| `GET /health` | без auth | `SELECT 1`, статус/версия |
| `GET /dashboard` | без auth (статика; API-запросы требуют admin-токен в браузере) | Read-only веб-дашборд: CVT, pass/rework, wait, токены, эксперименты, задачи, пулы (раздел 2.16) |
| `POST /v1/pools`, `GET /v1/pools`, `GET /v1/pools/{id}`, `PATCH /v1/pools/{id}` | admin | Пулы; PATCH требует `If-Match` (иначе `428 PRECONDITION_REQUIRED`), при несовпадении `412 REVISION_MISMATCH` |
| `POST /v1/tasks`, `GET /v1/tasks`, `GET /v1/tasks/{id}`, `PATCH /v1/tasks/{id}`, `POST /v1/tasks/{id}/cancel` | admin | Задачи; PATCH только для `blocked/ready` и с `If-Match`; фильтры списка `pool_id`, `status`, `capability`, `source`, `external_id`, `limit`, `cursor` |
| `POST /v1/adapters/http/tasks`, `POST /v1/adapters/http/tasks/batch`, `POST /v1/adapters/http/tasks/cancel`, `GET /v1/adapters` | admin | HTTP push-адаптер задач, отмена внешней задачи, статус всех pull-адаптеров (статические + из БД) (разделы 2.9, 2.9.4) |
| `GET/POST /v1/adapters/pull`, `GET/PUT/DELETE /v1/adapters/pull/{id}`, `POST /v1/adapters/pull/{id}/run` | admin | Управление pull-адаптерами из UI/API: создать, изменить, включить/выключить, удалить, запустить опрос сейчас (раздел 2.9.4) |
| `POST /v1/adapters/hooks/{sessionId}` | admin / ingest / владелец сессии | V1 hooks/gateway адаптер телеметрии: tool calls, usage, compaction → манифест и usage (раздел 2.10) |
| `POST /v1/code-graph/build`, `POST/GET /v1/code-graph/edges`, `POST /v1/tasks/{taskId}/profile` | admin | Граф кода: индексация checkout, внешние LSP/SCIP/manual рёбра, автопрофиль `context_needs` (раздел 2.11) |
| `GET/PUT /v1/sessions/{id}/context-manifest`, `POST /v1/sessions/{id}/context-events` | admin / ingest (телеметрия) / владелец | Ingest-токен допущен только к телеметрии; source `gateway/hooks/sdk` разрешён только admin/ingest |
| `POST /v1/artifacts/versions`, `GET /v1/artifacts/{id}`, `GET /v1/artifacts/{id}/versions/{version}` | admin | Регистрация версий, метаданные (без content) |
| `POST /v1/sessions`, `GET /v1/sessions/{id}`, `PATCH /v1/sessions/{id}`, `POST /v1/sessions/{id}/close` | admin (GET — владелец/admin) | Сессии; `scheduler_policy` (`context`/`baseline`/`shadow`/`auto`) и `assignment_source` фиксируются при создании; `frame` нельзя менять после первого lease (`409 FRAME_LOCKED`); `close` поддерживает `revoke_leases` |
| `POST /v1/tasks/{id}/verifications` | admin | `passed`/`failed` для `verification_pending` |
| `GET /v1/decisions/{id}`, `GET /v1/sessions/{id}/decisions` | владелец/admin | Decision log; содержит `policy_mode` и (в shadow) `recommendation` |
| `GET /v1/audit-log` | admin | Аудит успешных admin-мутаций (POST/PUT/PATCH/DELETE): action, path, status, request_id, actor; фильтры `action`, `actor_type`, cursor (раздел 2.6.1) |
| `POST /v1/maintenance/retention` | admin | Retention: `dry_run`/удаление старых `decisions`, `usage_records`, `audit_log` и истёкших `idempotency_keys` (раздел 2.6.1) |
| `GET /v1/metrics/summary` | admin | Сводка метрик |
| `GET /v1/metrics/experiments` | admin | Сравнение групп `context` / `baseline` / `shadow`: CVT, pass/rework rate, токены, wait, решения и agreement рекомендаций (раздел 2.13) |
| `GET /v1/metrics/savings` | admin | Экономия токенов и CVT: `baseline − context` на verified-задачу (+ оценка total) за окно; `available=false` при отсутствии одной из групп (раздел 2.18) |
| `GET /v1/metrics/p-success-model` | admin | Bucket-статистика эмпирической модели p_success (pool × model × context bucket): successes/trials/eligible и настройки blend (раздел 2.3.1) |
| `GET /v1/experiments/status` | admin | Состояние A/B-эксперимента: guardrail-проверки, `allowed`, `breached`, метрики control/treatment и счётчики `assignment_source` (раздел 2.14) |
| `POST /v1/batch-planner/plan` | admin | Глобальный план «следующей волны»: назначение ready-задач сессиям (greedy + локальный поиск), preview без создания lease (раздел 2.15) |
| `POST /v1/sessions/{sessionId}/handoff` | admin или токен этой сессии | Handoff-пакет состояния + (по умолчанию) новая сессия-преемник и закрытие исходной; активные lease блокируют до `revoke_leases=true` (раздел 2.17) |
| `GET /v1/handoffs/{handoffId}` | admin или токен source/replacement сессии | Сохранённый handoff-пакет (раздел 2.17) |
| `POST /v1/sessions/{id}/next-task`, `POST /v1/sessions/{id}/peek-next` | владелец/admin | Планировщик (long-poll до 25с) |
| `GET /v1/sessions/{id}/prefetch` | владелец/admin | Read-only план префетча: следующие задачи и артефакты для чтения/refresh (раздел 2.4.1) |
| `GET/PUT /v1/sessions/{id}/context-manifest`, `POST /v1/sessions/{id}/context-events`, `POST /v1/sessions/{id}/context` | владелец/admin | Манифест, телеметрия, чтение контекста |
| `GET /v1/leases/{id}`, `POST /v1/leases/{id}/{heartbeat,complete,fail,release}` | владелец/admin | Lease-операции; session-токен не может трогать чужой lease (`403`) |

#### 2.6.1. Аудит действий администратора и retention (FR-69)

**Audit log.** Auth-middleware автоматически пишет в таблицу `audit_log` (миграция `0007_audit_log.sql`) каждую **успешную** (2xx/3xx) admin-мутацию: `POST`/`PUT`/`PATCH`/`DELETE` по REST (кроме MCP-транспорта и `GET`/`HEAD`). Тело запроса и query-параметры не сохраняются — только `method`, `path`, шаблон маршрута `action` (например `POST /v1/pools`), `status`, `request_id` (`X-Request-Id`), `actor_type=admin`, `actor_session_id=null`, `created_at`. Ошибки валидации/авторизации и session/ingest-мутации в audit log не попадают; MCP-вызовы с session-токеном не логируются. Запись выполняется после ответа handler'а с таймаутом 2 с; ошибка записи логируется, но не ломает ответ.

```bash
curl "http://127.0.0.1:8787/v1/audit-log?limit=50&action=POST%20%2Fv1%2Fpools&actor_type=admin" \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN"
```

Ответ: `{"items":[{"id":"audit_...","actor_type":"admin","actor_session_id":null,"method":"POST","path":"/v1/pools","action":"POST /v1/pools","status":201,"request_id":"...","created_at":"..."}],"next_cursor":null}`. `limit` 1..100 (default 50), `action`/`actor_type` — точные фильтры, `cursor` — пагинация newest-first.

**Retention.** `POST /v1/maintenance/retention` (admin) чистит устаревшие данные только в своём workspace. Тело: `decisions_older_than_days`, `usage_older_than_days`, `audit_older_than_days` (каждое опционально, 1..3650; `null`/отсутствует — не трогать), `purge_expired_idempotency_keys` (default `true` — удаляет ключи с `expires_at < now()`), `dry_run` (default `false` — только посчитать). Возвращает `{"dry_run":false,"deleted":{"decisions":N,"usage_records":N,"audit_log":N,"idempotency_keys":N},"executed_at":"..."}`. Удаление идёт одной транзакцией; dry-run не меняет данные. Сам вызов retention тоже попадает в audit log (как admin-мутация).

Ограничения: отдельного планировщика retention нет — запускается внешним cron/вызовом; аудит не различает конкретного admin-пользователя (один `CB_ADMIN_TOKEN`), SSO/identity и хэширование IP не реализованы; аудит не пишет тела запросов и не покрывает session-мутации.

### 2.7. MCP (Streamable HTTP, `/v1/mcp`)

MCP доступен двумя способами с одинаковым набором инструментов и одной и той же реализацией (`httpapi.MCPHandler` / `httpapi.NewMCPServerForToken`):

- **встроенный эндпоинт** комбинированного сервера `cmd/context-broker`: `http://HOST:PORT/v1/mcp`;
- **отдельный процесс `cmd/cb-mcp`**: Streamable HTTP на `MCP_HOST:MCP_PORT` (по умолчанию `127.0.0.1:8788`, пути `/v1/mcp` и `/mcp`, плюс `/health`) **или** stdio-транспорт (`-transport stdio`) для MCP-клиентов, которые запускают сервер как дочерний процесс.

Оба HTTP-варианта принимают **только session-токен** (`401` без токена, `403` для admin). На каждый MCP-сервер (MCP-сессию) создаётся `mcp.Server`, связанный с аутентифицированной сессией; `Mcp-Session-Id` дополнительно привязывается к владельцу, поэтому чужой transport session нельзя переиспользовать с другим токеном. Инструменты (8):

| Инструмент | Назначение | Особенности |
|---|---|---|
| `next_task` | Получить/арендовать задачу | `wait_seconds` 0..25, `pool_ids`, `request_id`; возвращает `structuredContent` и компактный `content.text` (задача, lease/fencing/expiry, goal, acceptance, already_available / must_read / must_refresh / should_read / optional, инструкция завершения) |
| `peek_next` | Предпросмотр без lease | `max_candidates` 1..5; логирует `preview` |
| `renew_lease` | Heartbeat | `lease_id`, `fencing_token`, `extend_seconds` |
| `complete_task` | Завершение с evidence | `lease_id`, `fencing_token`, `summary`, `verification.checks`, `artifacts_touched`, `usage`; при нехватке evidence — tool error, lease активен |
| `fail_task` | Сообщить о провале | `failure_class`: `mechanical`, `approach`, `blocked_external`, `user_cancelled`, `context_lost`, `other`; `retry_requested` |
| `release_task` | Вернуть задачу без fail | `reason`: `budget`, `context_lost`, `user_cancel`, `other` |
| `get_context` | Чтение контекста | `artifact_id`/`ref`, `mode`, `version`, `since_version`, `max_tokens`, `focus`; ACL и pinned-версия как в REST |
| `report_usage` | Телеметрия | `usage`, `artifacts_read`, `compaction`, `context_reset`, `lease_id` |

Ошибки приложения в MCP возвращаются как результат инструмента с `isError: true`, `content.text = "<CODE>: <message>"` и `structuredContent = {"error":{...}}`, чтобы агент мог исправить аргументы, а не получал протокольный сбой. `next_task` в `content.text` не дублирует весь JSON — полный ответ лежит в `structuredContent`.

### 2.8. Отдельный MCP-сервер (`cmd/cb-mcp`)

Запуск по HTTP (по умолчанию):

```bash
cd go
make mcp
# или: MCP_PORT=8788 CB_ADMIN_TOKEN=... go run ./cmd/cb-mcp
curl http://127.0.0.1:8788/health
```

- `GET /health` — проверка соединения с PostgreSQL (`context-broker-mcp`).
- `POST /v1/mcp` и `POST /mcp` — Streamable HTTP MCP; авторизация `Authorization: Bearer cb_sess_...`, admin-токен отклоняется (`403`). Каждый MCP-транспорт привязан к сессии, `Mcp-Session-Id` нельзя переиспользовать с другим токеном.
- Сервер не отдаёт REST control plane — только MCP. База, конфиг и миграции (`CB_AUTO_MIGRATE`) общие с `cmd/context-broker`.

Пример конфигурации HTTP-клиента (MCP-клиент с поддержкой Streamable HTTP):

```json
{
  "mcpServers": {
    "context-broker": {
      "type": "http",
      "url": "http://127.0.0.1:8788/v1/mcp",
      "headers": { "Authorization": "Bearer cb_sess_ВАШ_ТОКЕН" }
    }
  }
}
```

Запуск через stdio (для Claude Desktop, VS Code, Cursor и других клиентов, спавнящих процесс):

```bash
cd go
CB_SESSION_TOKEN=cb_sess_ВАШ_ТОКЕН go run ./cmd/cb-mcp -transport stdio
# либо: make mcp-stdio CB_SESSION_TOKEN=cb_sess_...
```

В stdio-режиме токен берётся из `-token`, `CB_SESSION_TOKEN` или `CB_MCP_TOKEN` и проверяется один раз на старте; все вызовы инструментов выполняются в рамках этой сессии. `stdout` отдаётся только под JSON-RPC, все логи идут в `stderr`. Если токен не задан/невалиден или передан admin-токен — процесс завершается с ошибкой до начала MCP-сессии. Пример конфигурации:

```json
{
  "mcpServers": {
    "context-broker": {
      "command": "/absolute/path/to/go/cb-mcp",
      "args": ["-transport", "stdio"],
      "env": {
        "DATABASE_URL": "postgres://context_broker:context_broker@localhost:54329/context_broker",
        "CB_SESSION_TOKEN": "cb_sess_ВАШ_ТОКЕН"
      }
    }
  }
}
```

(Бинарник собирается `cd go && go build -o cb-mcp ./cmd/cb-mcp`; можно также указать `command: "go"`, `args: ["run", "./cmd/cb-mcp", "-transport", "stdio"]` и `cwd`.)

### 2.9. Адаптеры задач (HTTP push и HTTP pull)

Адаптеры поставляют задачи в пулы из внешних систем. Каждый адаптер нормализует вход в `ExternalTaskInput` и вызывает `service.UpsertExternalTask`, поэтому внешние задачи проходят ту же валидацию, что и `POST /v1/tasks`, и подчиняются тем же правилам планировщика, lease и верификации. У задачи появляются поля происхождения: `source` (`api` у обычных задач control plane), `external_id`, `external_url`, `external_metadata`; в PostgreSQL им соответствует миграция `0002_task_adapters.sql` с уникальным индексом `(workspace_id, source, external_id)` для непустого `external_id`.

Правила upsert (одинаковые для push и pull):
- новая пара `(source, external_id)` → задача создаётся (`created`, у одиночного push HTTP `201`);
- существующая задача в `blocked`/`ready` → поля обновляются (`updated`, HTTP `200`), `revision += 1`; если содержимое не изменилось, запись в БД не выполняется (`unchanged`, revision не растёт — важно для частого polling);
- задача в `leased`/`verification_pending`/`done`/`failed`/`cancelled` → не изменяется (`unchanged`), чтобы внешняя синхронизация не переписывала работу в полёте и историю;
- пустой `external_id` в push → всегда создаётся новая задача; pull-адаптер при отсутствии `external_id` вычисляет стабильный `auto-<sha256[:16]>` из содержимого элемента;
- создание/обновление, меняющее статус на `ready`, будит long-poll `next_task`; разные `source` с одинаковым `external_id` — разные задачи;
- `source` — короткое ASCII-имя `[A-Za-z0-9_.:-]{1,100}` (например `http`, `github`, `jira-prod`).

#### 2.9.1. HTTP push (работает без конфигурации)

Любая система может присылать задачи JSON-ом, используя admin Bearer-токен:

```bash
# Одна задача (идемпотентно по source + external_id)
curl -X POST http://127.0.0.1:8787/v1/adapters/http/tasks \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "source": "github",
    "external_id": "acme/shop#42",
    "external_url": "https://github.com/acme/shop/issues/42",
    "pool_id": "pool_backend",
    "title": "Fix login bug",
    "goal": "Login fails on empty password",
    "priority": 70, "value": 2,
    "capabilities": ["testing"],
    "context_needs": [{"ref": "repo://shop/auth/login.go", "necessity": "must", "operation": "edit"}],
    "verification": {"mode": "evidence", "required_evidence": ["tests"]},
    "metadata": {"repo": "shop", "labels": ["bug"]}
  }'
# → 201 {"action":"created","task":{...}}  (повтор с тем же external_id → 200 "updated" или "unchanged")

# Батч до 200 задач; ошибки валидации не срывают остальные элементы
curl -X POST http://127.0.0.1:8787/v1/adapters/http/tasks/batch \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"source":"http","tasks":[
        {"external_id":"A-1","pool_id":"pool_backend","title":"Task A1"},
        {"external_id":"A-2","pool_id":"pool_backend","title":"Task A2"}
      ]}'
# → 200 {"results":[...],"created":2,"updated":0,"unchanged":0,"failed":0}

# Отмена внешней задачи (например, issue закрыли в трекере)
curl -X POST http://127.0.0.1:8787/v1/adapters/http/tasks/cancel \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"source":"github","external_id":"acme/shop#42","reason":"closed upstream"}'
```

| Метод и путь | Тело | Ответ |
|---|---|---|
| `POST /v1/adapters/http/tasks` | `ExternalTaskInput` (поля как у `POST /v1/tasks` + `source`, `external_id`, `external_url`) | `{"action":"created\|updated\|unchanged","task":TaskView}` |
| `POST /v1/adapters/http/tasks/batch` | `{"source":"http","tasks":[...]}` (1..200) | `{"results":[{"index","external_id","action","task"\|"error"}],"created","updated","unchanged","failed"}` |
| `POST /v1/adapters/http/tasks/cancel` | `{"source","external_id","reason"}` | `{"task":TaskView}`; отменяет задачу и отзывает её активный/поданный lease; `404`, если внешняя задача не найдена |
| `GET /v1/adapters` | — | `{"adapters":[Status...],"endpoints":{...}}` — настроенные pull-адаптеры и их последние прогоны |

Найти внешние задачи можно через `GET /v1/tasks?source=github&external_id=...`; в `TaskView` возвращаются `source`, `external_id`, `external_url` и (если задано) `external_metadata`. Push-эндпоинты требуют admin-токен; выделенный ingest-токен (`cb_ing_`) остаётся задачей V1.

#### 2.9.2. HTTP pull (поллер внешнего JSON-фида)

Pull-адаптеры описываются JSON-файлом (`CB_ADAPTERS_FILE=adapters.example.json`) или inline JSON (`CB_ADAPTERS_JSON`), нормализуются при старте и запускаются фоновыми горутинами в `cmd/context-broker` (сразу первый опрос, затем каждые `interval_seconds`; останавливаются по SIGINT/SIGTERM). Пример — `adapters.example.json`:

```json
{
  "adapters": [
    {
      "name": "tracker-http",
      "type": "http",
      "pool_id": "pool_backend",
      "url": "https://tracker.example.com/api/tasks.json",
      "source": "tracker",
      "interval_seconds": 30,
      "timeout_seconds": 10,
      "tasks_path": "items",
      "headers": {"Authorization": "Bearer CHANGE_ME"},
      "field_map": {
        "external_id": "key",
        "title": "fields.summary",
        "goal": "fields.description",
        "priority": "fields.priority",
        "external_url": "url",
        "metadata": "meta"
      },
      "defaults": {
        "capabilities": ["repo:shop", "lang:go"],
        "verification": {"mode": "evidence", "required_evidence": ["tests"]},
        "value": 1.0,
        "priority": 50
      }
    }
  ]
}
```

- `type` — `http` (generic JSON), `github`, `jira`, `linear` или `sentry` (раздел 2.9.3); `method` — `GET` (по умолчанию) или `POST` с JSON-`body` (для `linear` тело по умолчанию — встроенный GraphQL-запрос); `headers` подмешиваются в запрос; `timeout_seconds` ограничивает запрос и ответ (лимит тела 8 MiB).
- `tasks_path` — путь к массиву задач в ответе (точка-разделитель, можно `items` или `data.tasks`; `"."` — если корень ответа сам массив; по умолчанию `tasks`). Элементы — JSON-объекты; поля называются как в `ExternalTaskInput` (`external_id`, `title`, `goal`, `priority`, `value`, `capabilities`, `context_needs`, `verification`, ...).
- `field_map` переопределяет поля задачи значениями из вложенных полей элемента (поддерживаются точки и индексы массивов: `fields.summary`, `items.0.title`); `defaults` подставляются для отсутствующих полей; `pool_id` и `source` всегда берутся из конфига адаптера. `external_id` может быть числом — он приводится к строке; если его нет, вычисляется стабильный `auto-<hash>`.
- `enabled: false` отключает адаптер (он остаётся в `GET /v1/adapters`). Ошибка HTTP/JSON/сети записывается в `last_error`, не роняет сервер и повторяется на следующем тике; битые элементы считаются в `failed`, остальные импортируются. Повторный опрос идемпотентен: неизменённые задачи получают `unchanged` без revision bump.
- `GET /v1/adapters` показывает по каждому адаптеру: `name`, `type`, `pool_id`, `url`, `source`, `enabled`, `interval_seconds`, `last_run_at`, `last_success_at`, `last_error`, `fetched`, `created`, `updated`, `unchanged`, `failed`. Если адаптеры не настроены, `adapters` — пустой массив.

Для систем, не покрытых встроенными коннекторами (2.9.3), расширение сводится к реализации интерфейса `adapters.Source` (`Name()`, `PollOnce(ctx)`) или внешнему конвертеру, который присылает нормализованные задачи на push-эндпоинт; ядро планировщика и lease при этом не меняется.

#### 2.9.3. Специализированные коннекторы (GitHub Issues, Jira, Linear, Sentry)

Pull-адаптеры умеют не только generic JSON (`type: "http"`), но и разбирать ответы четырёх трекеров «из коробки»: `type` может быть `github`, `jira`, `linear` или `sentry`. Коннектор — тот же `HTTPPoller` и тот же `UpsertExternalTask`: меняются только URL/метод/путь к массиву и преобразование элемента провайдера в `ExternalTaskInput`. Ядро планировщика, lease и верификация не меняются.

```json
{
  "adapters": [
    {
      "name": "github-shop", "type": "github", "pool_id": "pool_backend",
      "url": "https://api.github.com/repos/acme/shop/issues?state=open&per_page=100",
      "headers": {"Authorization": "Bearer ghp_..."},
      "defaults": {"capabilities": ["repo:shop", "lang:go"], "verification": {"mode": "evidence", "required_evidence": ["tests"]}}
    },
    {
      "name": "jira-eng", "type": "jira", "pool_id": "pool_backend",
      "url": "https://acme.atlassian.net/rest/api/3/search?jql=project=ENG%20AND%20statusCategory%3D%22To%20Do%22",
      "headers": {"Authorization": "Basic ..."}
    },
    {
      "name": "linear-eng", "type": "linear", "pool_id": "pool_backend",
      "url": "https://api.linear.app/graphql",
      "headers": {"Authorization": "lin_api_..."},
      "defaults": {"capabilities": ["repo:shop", "lang:go"], "verification": {"mode": "evidence", "required_evidence": ["tests"]}}
    },
    {
      "name": "sentry-shop", "type": "sentry", "pool_id": "pool_backend",
      "url": "https://sentry.io/api/0/projects/acme/shop/issues/?query=is:unresolved",
      "headers": {"Authorization": "Bearer sntrys_..."}
    }
  ]
}
```

| `type` | Метод и тело по умолчанию | `tasks_path` по умолчанию | Что извлекается |
|---|---|---|---|
| `github` | `GET` | `"."` (корень — массив issues) | `external_id = owner/repo#number` (из `repository_url`/`html_url`), `title`, `goal = body`, `external_url = html_url`, `metadata = {provider, repository, number, state, author, labels}`; pull requests (`pull_request` != null) пропускаются |
| `jira` | `GET` | `"issues"` | `external_id = key`, `title = fields.summary`, `goal = fields.description` (строка или ADF → текст), `external_url = <origin>/browse/<key>` из `self`, `priority` из `fields.priority.name` (Highest/High/Medium/Low/Lowest → 90/70/50/30/10), `metadata = {provider, labels, priority, status, issue_type, project, assignee}` |
| `linear` | `POST` с GraphQL-запросом по умолчанию (`issues(first: 50)`) | `"data.issues.nodes"` | `external_id = identifier`, `title`, `goal = description`, `external_url = url`, `priority` (1 urgent→95, 2 high→80, 3 medium→60, 4 low→40), `metadata = {provider, labels, state, team, priority}` |
| `sentry` | `GET` | `"."` (корень — массив issues) | `external_id = shortId` (fallback `id`/`groupId`), `title`, `goal = culprit + metadata.value`, `external_url = permalink`, `priority` по `level` (fatal 90, error 75, warning 50, info 30, debug 10), `metadata = {provider, level, status, count, first_seen, last_seen, project}` |

Правила коннекторов:
- если `source` не задан, для `http` он по умолчанию равен `name`, а для коннекторов — типу (`github`, `jira`, `linear`, `sentry`); `pool_id` и `source` всегда берутся из конфига;
- `tasks_path`, `method`, `body` можно переопределить вручную; `body` разрешён только для `POST`, должен быть валидным JSON (до 64 KiB), `Content-Type: application/json` подставляется, если заголовок не задан;
- для `linear` при пустом `body` подставляется встроенный GraphQL-запрос `issues(first: 50)`; свой запрос можно передать в `body`, а ответ обязан содержать массив в `tasks_path` (по умолчанию `data.issues.nodes`);
- `defaults` подставляют отсутствующие поля (например, `capabilities`, `verification`, `auto_profile`, `write_scope`), `field_map` может переопределить любое поле по пути в исходном JSON провайдера (например, `"title": "fields.summary"`);
- авторизация передаётся через `headers` (GitHub: `Bearer <pat>`, Jira: `Basic <base64(email:token)>`, Linear: `Authorization: <api_key>`, Sentry: `Bearer <token>`); заголовки не попадают в `GET /v1/adapters` и логи;
- двусторонней синхронизации статусов нет: задачи создаются/обновляются в брокере, а закрытие в трекере можно транслировать через `POST /v1/adapters/http/tasks/cancel`.

#### 2.9.4. Pull-адаптеры через API/UI (`pull_adapters`)

Кроме статических адаптеров из `CB_ADAPTERS_FILE` / `CB_ADAPTERS_JSON`, адаптеры можно добавлять во время работы через дашборд или REST. Они хранятся в таблице `pull_adapters` (миграция `0008_pull_adapters.sql`) и обслуживаются тем же `adapters.Manager`: фоновый watcher раз в ~2 с синхронизирует БД с запущенными поллерами; CRUD-хендлеры дополнительно триггерят синхронизацию сразу. Статические адаптеры остаются read-only (`managed: false`, `id` отсутствует).

Эндпоинты (admin):
- `GET /v1/adapters/pull` — список сохранённых адаптеров (safe-view: `headers_set` содержит только имена заголовков, значения токенов никогда не возвращаются);
- `POST /v1/adapters/pull` — создать; тело как у `HTTPConfig` (раздел 2.9.2) + `pool_id`; тип/метод/`tasks_path`/`source`/`body` нормализуются по правилам коннекторов (`github`/`jira`/`linear`/`sentry`/`http`);
- `GET /v1/adapters/pull/{id}` — получить;
- `PUT /v1/adapters/pull/{id}` — заменить конфиг; **если `headers` отсутствует/null — сохранённые заголовки остаются**, явный `{}` их очищает; `enabled` null сохраняет текущее значение; `revision` растёт;
- `DELETE /v1/adapters/pull/{id}` — удалить (поллер останавливается, уже импортированные задачи остаются);
- `POST /v1/adapters/pull/{id}/run` — синхронно выполнить один опрос и вернуть runtime `Status` (`fetched/created/updated/unchanged/failed/last_error`).

```bash
curl -X POST http://127.0.0.1:8787/v1/adapters/pull \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "github-shop", "type": "github", "pool_id": "pool_backend",
    "url": "https://api.github.com/repos/acme/shop/issues?state=open",
    "headers": {"Authorization": "Bearer ghp_..."},
    "interval_seconds": 30,
    "defaults": {"capabilities": ["repo:shop", "lang:go"], "verification": {"mode": "evidence", "required_evidence": ["tests"]}}
  }'
```

Правила:
- `name` уникален в workspace (`409 ADAPTER_NAME_CONFLICT`); `pool_id` должен существовать в workspace (`404`); невалидный тип/URL/метод/тело — `422 VALIDATION_ERROR` (та же нормализация `adapters.NormalizeConfig`, что для файла конфига);
- `GET /v1/adapters` объединяет статические и DB-адаптеры; поля `id` и `managed` показывают, что можно редактировать/удалять через API/UI; `enabled: false` останавливает фоновый поллер, но адаптер остаётся в списке и доступен для `run` и повторного включения;
- задачи из DB-адаптера импортируются в workspace адаптера (не только в `CB_WORKSPACE_ID`), с идемпотентным upsert по `(source, external_id)`;
- секреты (`headers`) хранятся в JSONB и не логируются; ответы API содержат только `headers_set`. Передавайте API только по доверенному контуру/TLS.

В UI дашборда (`/dashboard`, раздел 2.16) есть секция **«Адаптеры проектов»**: таблица со статусом, последним запуском и ошибками; кнопки «Добавить адаптер», «Проверить», «Изменить», «Выключить/Включить», «Удалить». Форма поддерживает название, тип (`http`/GitHub/Jira/Linear/Sentry), пул, URL, source, интервал/таймаут, путь к задачам, capabilities, `Authorization`, дополнительные заголовки JSON и defaults JSON; при редактировании секреты не показываются, а пустые поля заголовков сохраняют текущие значения.

Ограничения: watcher синхронизирует БД каждые ~2 с (не мгновенно между репликами); при нескольких репликах каждый процесс опрашивает DB-адаптеры (как и статические), отдельной leader-election/очереди нет; `field_map`/`body` в UI не редактируются (сохраняются при изменении/включении существующего адаптера, задаются через API); история изменений адаптера не ведётся (только audit log admin-мутаций).

#### 2.9.5. OpenSpec адаптер (локальные `openspec/changes/*/tasks.md`)

Встроенный тип `openspec` читает задачи прямо с локального диска (без HTTP-сервера и промежуточного скрипта). Конфиг: `"type": "openspec"`, `"path": "/path/to/project"` (корень проекта, где лежит `openspec/`, либо сам каталог `openspec/`), `pool_id`, при необходимости `source` (по умолчанию `openspec`), `interval_seconds`, `defaults` (например `capabilities`, `verification`, `auto_profile`, `write_scope`); `url`/`method`/`headers` не используются. В UI при выборе типа **OpenSpec** поле URL скрывается и появляется «Путь к проекту OpenSpec».

Что импортируется:
- файлы `<path>/openspec/changes/<change>/tasks.md` (скрытые каталоги и `archive/` пропускаются);
- только открытые чекбоксы `- [ ]` / `* [ ]`; отмеченные `- [x]` не импортируются;
- `external_id = <change>:<task-number>` (например `add-login:1.1`), а для пунктов без номера — `<change>:line<номер строки>`;
- `title` — текст пункта без номера, `goal` — `OpenSpec change`, `Section`, текст задачи и excerpt из `proposal.md` (fallback `design.md`, до ~1600 символов);
- `metadata` (в задаче — `external_metadata`): `openspec_change`, `openspec_section`, `openspec_task`, `openspec_file` (например `add-login/tasks.md`), `openspec_files` (найденные в тексте задачи пути);
- **авто-контекст:** если в тексте задачи упомянуты файлы (`src/auth/service.ts` или в бэктиках), адаптер нормализует пути и ищет зарегистрированные артефакты по точному `ref` или суффиксу `.../<path>`; для найденных файлов добавляются `context_needs` (`necessity=must`, `operation=edit` для глаголов add/create/implement/update/fix/... иначе `read`) и `write_scope` для edit-задач. Это даёт context-политике реальную привязку к контексту и позволяет экономить токены на повторных чтениях;
- повторный опрос идемпотентен (upsert по `(source, external_id)`), новые пункты добавляются, изменённые обновляются, неизменённые остаются `unchanged`.

```bash
curl -X POST http://127.0.0.1:8787/v1/adapters/pull \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "name": "openspec-login", "type": "openspec", "pool_id": "pool_backend",
    "path": "/Users/me/project", "interval_seconds": 60,
    "defaults": {"capabilities": ["testing"], "verification": {"mode": "evidence", "required_evidence": ["tests"]}}
  }'
```

В БД добавлена колонка `path` (миграция `0009_pull_adapters_path.sql`). Ограничения: при отметке `- [x]` уже импортированная задача в брокере не отменяется и не закрывается автоматически (как и исчезнувшие элементы HTTP-фида) — её нужно завершить/отменить через API; вложенные списки и нестандартные форматы `tasks.md` не парсятся; путь читается процессом `context-broker` (нужен доступ к файловой системе проекта на хосте/в контейнере).

### 2.10. V1 hooks/gateway адаптер телеметрии и ingest-токен

Чтобы манифест и usage обновлялись автоматически по мере работы агента (как в целевом V1), добавлены:

- **Ingest-токен** `CB_INGEST_TOKEN` (`cb_ing_...`): отдельный Bearer-токен, который умеет **только телеметрию** — `POST /v1/adapters/hooks/{sessionId}`, `GET/PUT /v1/sessions/{id}/context-manifest` и `POST /v1/sessions/{id}/context-events`. Он не может вызывать `next_task`, lease-операции, `context`, control plane или `GET /v1/adapters` (там `403`), и может писать source `gateway`/`hooks`/`sdk` (в отличие от session-токена). Если `CB_INGEST_TOKEN` не задан, ingest-аутентификация выключена. Токен должен отличаться от `CB_ADMIN_TOKEN`.
- **Hooks-адаптер** `POST /v1/adapters/hooks/{sessionId}`: принимает нормализованные события хуков harness/gateway и сам переводит их в `context-events`:

```bash
curl -X POST http://127.0.0.1:8787/v1/adapters/hooks/$SESSION_ID \
  -H "Authorization: Bearer $CB_INGEST_TOKEN" -H "Content-Type: application/json" \
  -d '{
    "source": "hooks",
    "repo_ref": "repo://shop/",
    "repo_root": "/workspace/shop",
    "events": [
      {"hook": "PostToolUse", "tool": "Read", "file_path": "/workspace/shop/foo.go", "tokens": 1800, "cache_state": "hot"},
      {"hook": "post_tool_use", "tool": "Edit", "file_path": "/workspace/shop/foo.go"},
      {"hook": "Stop", "usage": {"uncached_input_tokens": 1000, "cache_read_input_tokens": 5000, "output_tokens": 200}},
      {"hook": "PreCompact", "retained_artifact_ids": ["art_foo"]}
    ]
  }'
# → 200 {"accepted":4,"applied_events":4,"ignored":0,"unmatched":0,"source":"hooks",
#        "mapped":{"artifacts_seen":1,"artifacts_written":1,"usage":1,"compaction":1,...},
#        "manifest_revision":2,"estimated_cost_usd":0.0075,"budget_spent_usd":0.0075}
```

Маппинг событий:

| Hook (нормализуется: `PostToolUse` == `post_tool_use` == `post-tool-use`) | Действие |
|---|---|
| `post_tool_use`, `tool_use`, `tool_result` + read-инструмент (`Read`, `read_file`, `view`, `grep`, ...) | `artifacts_seen`: артефакт становится `in_context`, cache_state по умолчанию `warm` (можно передать `hot/warm/cold/unknown`), токены из события или `size_tokens`; у trusted ingest confidence 0.6 |
| `post_tool_use` + write/edit-инструмент (`Edit`, `Write`, `MultiEdit`, `apply_patch`, ...) | `artifact_written`: запись манифеста становится `unknown`/`cold`/confidence 0 — старый контекст больше не считается актуальным |
| `artifact_written`, `artifact_evicted`, `artifacts_seen` | явные события без классификации инструмента |
| `PreCompact`, `compaction` | `compaction` с `retained_artifact_ids` (если поле не задано — весь манифест становится `unknown/cold`; `[]` — тоже всё) |
| `reset`, `context_reset` | `reset`: весь манифест `unknown/cold`, `used_tokens=0` |
| `usage`, `Stop`, `SessionEnd`, `gateway_response` с полем `usage` | `usage`-событие (стоимость по тарифам, обновление бюджета); без `usage` — `ignored` |
| `PreToolUse` и неизвестные хуки | `ignored` (не меняют манифест и не двигают revision) |

Правила:
- **Определение артефакта.** Явные `artifact_id` / `artifact_ref` в событии или `file_path`, смапленный через `repo_root` + `repo_ref` (абсолютный путь вне `repo_root` не маппится). Если файл не найден среди артефактов — событие учитывается в `unmatched`; если у события вообще нет локации (например, `Bash`) — в `ignored`. Полезно для отладки: `unmatched > 0` значит, что инструмент работал с файлом, которого нет в реестре артефактов.
- **Action override.** В событии можно указать `"action": "seen|written|evicted"` и не полагаться на эвристику по имени инструмента.
- **Доверие.** Admin/ingest-токен может заявлять `hooks|gateway|sdk` (и тогда cache confidence = 0.6). Session-токен может обращаться к адаптеру только для своей сессии, но его события принудительно понижаются до `self_report` (confidence 0.4; hot-контекст не даёт `AFFINITY_HOT`, только `AFFINITY_FRESH`). Чужая сессия → `403`.
- **Один батч — одна ревизия.** Как и `context-events`, пачка событий увеличивает `manifest_revision` на 1 (только если были применённые события). Если все события `ignored`/`unmatched`, ревизия не меняется.
- **Совместимость с Claude Code / OpenHands / своим gateway.** Достаточно настроить хук на POST в `/v1/adapters/hooks/{sessionId}` и передавать имя инструмента, `file_path` и (опционально) usage — либо отправлять уже нормализованные события `usage`/`compaction`/`reset`. Пример payload выше покрывает основной цикл: чтение → запись → usage → компакция.

### 2.11. Граф кода и автопрофиль `context_needs`

Чтобы не задавать `context_needs` каждой задаче вручную, добавлен граф кода и профилировщик, который выводит нужный контекст из структуры репозитория и истории изменений. Он работает поверх `code_edges` (миграция `0003_code_graph.sql`): узлы — refs артефактов (`repo://...`), рёбра — типизированные связи. Ядро планировщика не меняется: профиль — это обычные `ContextNeed`, которые затем проходят `context_delta`, locality gate и scoring.

**Источники рёбер:**
- `imports` — встроенный анализ импортов: Go (по `go.mod`: `example.com/shop/pkg/bar` → файлы пакета), Python (`import`/`from ... import`, включая относительные), JS/TS (`import/export/require` с разрешением расширений и `index.*`). Confidence 0.7–0.75.
- `test_of` — по соглашениям об именах: `foo_test.go → foo.go`, `*.test.ts/*.spec.ts`, `test_*.py`/`*_test.py`, `*Test.java` → исходник. Confidence 1.0.
- `co_change` — по истории git (`git log --name-only`, до 1000 последних коммитов): для каждой пары файлов, менявшихся вместе, `weight = число коммитов`, `confidence = commits / max(changes_a, changes_b)`; рёбра с confidence < 0.2 отбрасываются.
- `reference` — встроенный [tree-sitter](https://tree-sitter.github.io/) пасс (CGO) по Go, Python, JS/JSX/TS/TSX и Java: извлекает определения функций/методов/классов/типов/интерфейсов и вызовы (`foo.Bar()`, `new X()`, JSX-компоненты `<Card />`), затем связывает файл-источник с файлом-определением в пределах одного языка. 1 определение → confidence 0.7, 2 определения → 0.45, >2 — символ считается неоднозначным и пропускается; неэкспортированные определения умножают confidence на 0.85. В `evidence`: `{"tool":"tree-sitter","language":"go","symbols":["Bar"],"references":2}`. `reference`-рёбра, созданные tree-sitter, пересоздаются при переиндексации; внешние рёбра (LSP/SCIP/manual) с тем же ключом не перезаписываются.
- `symbol`, `reference`, `related` — внешние рёбра: их можно запушить из LSP/SCIP/собственного индексатора или вручную через `POST /v1/code-graph/edges`; они не удаляются при переиндексации (Rebuild заменяет только `imports`/`test_of`/`co_change` и `reference` с `evidence.tool = "tree-sitter"`).

**API (только admin):**

```bash
# 1. Проиндексировать checkout (читает файлы с сервера; include_git по умолчанию true)
curl -X POST http://127.0.0.1:8787/v1/code-graph/build \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"root":"/abs/path/to/repo","repo_ref":"repo://shop/","include_git":true,"max_commits":200}'
# → 200 {"repo_ref":"repo://shop/","files":120,"edges":87,"imports":54,"test_links":28,
#        "co_change_edges":5,"symbols":310,"reference_edges":41,"tree_sitter":true,
#        "git_used":true,"skipped_files":0}

# 2. Добавить внешние рёбра (например, из SCIP/LSP)
curl -X POST http://127.0.0.1:8787/v1/code-graph/edges \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"edges":[{"from_ref":"repo://shop/pkg/foo.go","to_ref":"repo://shop/pkg/unrelated.go",
                 "kind":"symbol","weight":2,"confidence":0.9,"evidence":{"tool":"scip"}}]}'

# 3. Посмотреть рёбра: фильтры ref (любой конец) и kind, счётчики по видам
curl "http://127.0.0.1:8787/v1/code-graph/edges?ref=repo://shop/pkg/foo.go&limit=100" \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN"

# 4. Автопрофиль задачи: preview или apply
curl -X POST http://127.0.0.1:8787/v1/tasks/$TASK_ID/profile \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"apply":true,"seed_refs":["repo://shop/pkg/extra.go"],"max_needs":8,"min_confidence":0.3,"max_depth":2}'
```

`POST /v1/tasks` и `ExternalTaskInput` (push/pull адаптеры, `defaults` в конфиге) поддерживают `"auto_profile": true`: если задача создана без `context_needs`, профиль применяется сразу при создании/обновлении. Это удобно для внешних задач (GitHub/Jira/HTTP): достаточно заголовка с упоминанием файла или `write_scope`.

**Как строится профиль (`codegraph.Profile`):**
1. **Seeds** (всегда `necessity=must`, `confidence=1.0`):
   - `write_scope` задачи: точный ref → `operation=edit`; префикс, оканчивающийся на `/`, → все артефакты под ним (`edit`);
   - явные `seed_refs` из запроса → `operation=read`;
   - упоминания артефактов в `title + goal + acceptance_criteria`: полный ref, имя файла (`foo.go`) или путь-суффикс (`web/app.ts`) → `operation=read`.
2. **BFS по рёбрам** от seeds до `max_depth` (по умолчанию 2, максимум 3), с затуханием уверенности `0.6^(depth-1)`:
   - `test_of`: тест для seed-исходника → `should read`, confidence `0.9`; исходник под тестом → `should read`, `0.95`;
   - `imports`: зависимость, которую импортирует seed → `should read`, confidence `edge.confidence * 0.85` (`0.595` для Go, `0.638` для JS/TS); обратное ребро (кто импортирует seed) → `may read`, `edge.confidence * 0.45`;
   - `co_change`: `should read` при итоговом confidence ≥ 0.5, иначе `may read`, база `edge.confidence * 0.9`;
   - `symbol` / `reference` / `related`: `should read`, `edge.confidence * 0.8`.
3. **Фильтры:** в профиль попадают только refs, зарегистрированные в `artifacts` (никаких «висячих» must-артефактов); итоговый confidence должен быть ≥ `min_confidence` (по умолчанию 0.3); сортировка — `must → should → may`, затем confidence desc, затем ref; обрезка до `max_needs` (по умолчанию 8, максимум 50).
4. **Apply:** для задачи в `blocked`/`ready` `context_needs` заменяются профилем, `write_scope` дополняется refs из нужд с `operation in edit/create/delete` (существующий scope сохраняется), `revision += 1`. Для `leased`/`verification_pending`/`done`/`failed`/`cancelled` — `409 TASK_LEASED`; preview (`apply=false`) ничего не меняет. `reason` каждого need начинается с `code_graph:` и содержит источник (`seed (write_scope)`, `imports bar.go (via foo.go)`, `test_of foo_test.go (via foo.go)`, `co_change ...`, `symbol ...`).

Ограничения: tree-sitter даёт синтаксис и локальные имена, но не type resolution — символ с >2 определениями в одном языке пропускается, возможны ложные `reference`-связи для одноимённых методов (например, `Error()`/`String()`); импортные/тестовые эвристики и git co-change остаются как есть. Для точной семантики используйте внешние рёбра LSP/SCIP. Tree-sitter собирается с CGO (нужен C-компилятор); при `CGO_ENABLED=0` сервис собирается и работает, но `tree_sitter=false`, `symbols=0`, `reference_edges=0`. `POST /v1/code-graph/build` читает локальную файловую систему от имени процесса сервера (только admin, не предназначен для недоверенных пользователей); git co-change учитывает не более 50 файлов на коммит и 1000 коммитов.

### 2.12. Shadow / baseline политики (FR-57)

Для безопасной проверки гипотезы «context-aware планировщик снижает CVT» без изменения поведения агента добавлена фиксация политики на уровне сессии. При создании сессии admin указывает `scheduler_policy`:

| Политика | Что выдаётся агенту | Что пишется в decision log |
|---|---|---|
| `context` (по умолчанию) | обычный context-aware победитель (scoring v0 + locality gate) | `policy_mode="context"`, `recommendation` отсутствует |
| `baseline` (контрольная группа) | победитель по priority/FIFO fallback (priority + SLA aging), без учёта affinity | `policy_mode="baseline"`, все кандидаты с `fallback=true`, `recommendation` отсутствует |
| `shadow` | тот же baseline-победитель, что и в контрольной группе — агент не видит разницы | `policy_mode="shadow"`, `selected_task_id` = фактически выданный baseline-таск, `recommendation` = что выбрал бы context-aware планировщик |

```bash
curl -X POST http://127.0.0.1:8787/v1/sessions \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"agent":{"key":"backend-agent","name":"backend-agent-shadow","capabilities":["repo:shop","lang:go"],
       "provider":"anthropic","model":"claude-sonnet"},"pool_ids":["pool_backend"],
       "acl_subjects":["team:backend"],"context_window_tokens":100000,"scheduler_policy":"shadow"}'
```

`policy_mode` и `recommendation` возвращаются в `GET /v1/decisions/{id}` и `GET /v1/sessions/{id}/decisions`:

```json
{
  "result": "leased",
  "selected_task_id": "task_cold",
  "policy_mode": "shadow",
  "fallback": true,
  "reason_codes": ["FALLBACK_PRIORITY", "HIGH_VALUE"],
  "candidates": [{"task_id": "task_cold", "rank": 1, "chosen": true, "fallback": true}],
  "recommendation": {
    "task_id": "task_hot",
    "score": 31.32,
    "fallback": false,
    "reason_codes": ["AFFINITY_HOT", "LOW_DELTA"],
    "components": {"p_success": 0.74, "cost_add_usd": 0.0063, "cost_compute_usd": 0.045375, "...": "..."},
    "estimated_new_context_tokens": 0
  }
}
```

Детали:
- Политика фиксируется в `sessions.scheduler_policy` при создании и не меняется через `PATCH /sessions/{id}` (целостность эксперимента); недопустимое значение → `422 VALIDATION_ERROR`.
- Baseline/shadow ранжирование использует тех же кандидатов после всех обязательных фильтров (capability, path-локи, зависимости, `missing_must`-артефакты, лимиты, бюджет): меняется только порядок выбора. Поэтому shadow никогда не выдаёт задачу, нарушающую инварианты безопасности.
- `recommendation` считается по context-aware скорингу (с locality gate) и логируется для `leased`, `preview` (`peek_next`) и не пишется для `no_task`; в `next_task`-ответе рекомендация не раскрывается агенту, чтобы не влиять на его поведение.
- `candidates[]` в shadow — топ-3 фактической (baseline) политики с `chosen=true` у выданной задачи; `recommendation` — отдельный объект, поэтому анализ shadow-логов не смешивает фактический и рекомендательный ранги.
- Это кирпич для A/B: сейчас группа задаётся вручную при создании сессии (например, харнесс создаёт `context`- и `shadow`/`baseline`-сессии). Сравнительный отчёт по группам — `GET /v1/metrics/experiments` (раздел 2.13); автоматического разбиения 50/50 и guardrail-порогов пока нет.

### 2.13. Отчёт по эксперименту: `GET /v1/metrics/experiments`

Эндпоинт (admin) сравнивает группы сессий по `scheduler_policy` за окно `[from, to)` и отвечает на два вопроса: (1) снижает ли context-aware политика CVT относительно baseline; (2) насколько рекомендации shadow-режима совпадают с фактической выдачей и доходят ли рекомендованные задачи до `done`.

```bash
curl "http://127.0.0.1:8787/v1/metrics/experiments?from=2026-12-28T00:00:00Z&to=2026-12-29T00:00:00Z&pool_id=pool_backend" \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN"
```

Ответ:

```json
{
  "from": "2026-12-28T00:00:00Z",
  "to": "2026-12-29T00:00:00Z",
  "groups": [
    {
      "policy": "context",
      "sessions": 3,
      "verified_tasks": 10,
      "failed_tasks": 2,
      "total_cost_usd": 0.42,
      "cost_per_verified_task_usd": 0.042,
      "pass_rate": 0.8333,
      "rework_rate": 0.2,
      "p95_wait_seconds": 0.016,
      "tokens": {"uncached_input": 10000, "cache_read": 90000, "cache_write": 2000, "output": 12000},
      "tokens_per_verified_task": 11400,
      "decisions": {"leased": 12, "no_task": 3, "preview": 1},
      "shadow": {
        "recommendation_decisions": 0, "agreements": 0, "disagreements": 0,
        "agreement_rate": null, "recommended_tasks_total": 0, "recommended_tasks_done": 0,
        "selected_tasks_total": 0, "selected_tasks_done": 0
      }
    },
    {"policy": "baseline", "...": "..."},
    {
      "policy": "shadow",
      "sessions": 2,
      "decisions": {"leased": 8, "no_task": 1, "preview": 0},
      "shadow": {
        "recommendation_decisions": 8,
        "agreements": 5,
        "disagreements": 3,
        "agreement_rate": 0.625,
        "recommended_tasks_total": 4,
        "recommended_tasks_done": 2,
        "selected_tasks_total": 6,
        "selected_tasks_done": 5
      }
    }
  ]
}
```

Как считается:
- **Группы** всегда три (`context`, `baseline`, `shadow`) в фиксированном порядке; `sessions` — число всех сессий workspace с этой политикой.
- **Задачные метрики** (`verified_tasks`, `failed_tasks`, `total_cost_usd`, `cost_per_verified_task_usd`, `pass_rate`, `rework_rate`, `p95_wait_seconds`, `tokens`, `tokens_per_verified_task`) считаются как в `/v1/metrics/summary`, но задача относится к группе по политике сессии из её **последнего lease** (кто выполнял/провалил задачу); `pool_id` фильтрует именно задачи. `pass_rate = done / (done + failed)`.
- **Решения** (`decisions.leased/no_task/preview`) группируются по политике сессии из `decisions.session_id` за окно; фильтр `pool_id` на них не влияет (решение принимается до выбора задачи).
- **Shadow-качество** считается только по decision-записям с непустым `recommendation`: `recommendation_decisions`, `agreements` (`recommendation.task_id == selected_task_id`), `disagreements`, `agreement_rate` (`null`, если рекомендаций не было), `recommended_tasks_total/done` (уникальные рекомендованные задачи и сколько из них сейчас в `done`), `selected_tasks_total/done` (уникальные выданные задачи в shadow-решениях и сколько из них `done`).
- **Guardrail-порогов** и автоматического 50/50 распределения сессий по-прежнему нет: группа задаётся при создании сессии; отчёт даёт данные для решения о раскатке.

### 2.14. Автоматическое A/B-разбиение и guardrail-пороги (FR-58)

Чтобы не назначать группу вручную, сессию можно создать с `"scheduler_policy": "auto"`: сервер сам распределяет её между control и treatment и останавливает набор в treatment при нарушении guardrail-порогов. Конфигурация задаётся JSON-ом в `CB_EXPERIMENT_CONFIG`:

```bash
export CB_EXPERIMENT_CONFIG='{
  "enabled": true,
  "control_policy": "baseline",
  "treatment_policy": "context",
  "treatment_share": 0.5,
  "window_hours": 168,
  "guardrails": {
    "min_verified_tasks": 10,
    "max_cvt_ratio": 1.0,
    "min_pass_rate_delta": -0.05,
    "max_p95_wait_ratio": 1.5
  }
}'
```

Дефолты при пустых полях: `control_policy=baseline`, `treatment_policy=context`, `treatment_share=0.5`, `window_hours=168`, `min_verified_tasks=10`, `max_cvt_ratio=1.0`, `min_pass_rate_delta=-0.05`, `max_p95_wait_ratio=1.5`. Допустимые политики в A/B — только `baseline` и `context` (должны различаться); `shadow` остаётся отдельным режимом и в auto не назначается. `enabled=false` (или пустой env) отключает auto: `"scheduler_policy": "auto"` вернёт `422 VALIDATION_ERROR`.

**Как происходит назначение (`POST /v1/sessions`):**
- явные `context`/`baseline`/`shadow` работают как раньше и получают `assignment_source="explicit"`; отсутствие поля = `context` (обратная совместимость);
- `auto` берёт детерминированный bucket из SHA-256 `session_id + ":ab-experiment"` (`bucket ∈ [0,1)`): `bucket < treatment_share` → treatment, иначе control; одинаковый id всегда попадает в одну группу;
- `assignment_source` в сессии: `auto_treatment`, `auto_control` или `auto_guardrail` (бакет treatment, но guardrail нарушен — сессия уходит в `control_policy`);
- решение о guardrail пересчитывается перед каждой выдачей auto-сессии в treatment по метрикам за последние `window_hours`; уже созданные сессии не перепривязываются.

**Guardrails** (`GET /v1/experiments/status` или внутри того же расчёта):
1. Пока в control или treatment меньше `min_verified_tasks` verified-задач — статус `collecting`, `allowed=true`, treatment назначается (данных ещё мало).
2. Иначе считаются три проверки по `GET /v1/metrics/experiments` (группы по политике сессии последнего lease задачи; в метрики попадают все сессии workspace, не только auto):
   - `max_cvt_ratio`: `CVT_treatment / CVT_control <= threshold`;
   - `min_pass_rate_delta`: `pass_rate_treatment - pass_rate_control >= threshold`;
   - `max_p95_wait_ratio`: `p95_wait_treatment / p95_wait_control <= threshold`.
3. Если хотя бы одна проверка провалена: `allowed=false`, `status="guardrail_breached"`, `breached=[...]`; новые auto-сессии с treatment-бакетом получают `control_policy` и `assignment_source="auto_guardrail"`. Когда окно сдвинется и метрики снова в пределах порогов, назначение treatment автоматически возобновится.

```bash
curl http://127.0.0.1:8787/v1/experiments/status -H "Authorization: Bearer $CB_ADMIN_TOKEN"
```

```json
{
  "enabled": true,
  "control_policy": "baseline",
  "treatment_policy": "context",
  "treatment_share": 0.5,
  "window_hours": 24,
  "allowed": false,
  "status": "guardrail_breached",
  "breached": ["max_cvt_ratio"],
  "checks": [
    {"name": "min_verified_tasks", "passed": true, "threshold": 2, "treatment": 2, "control": 2},
    {"name": "max_cvt_ratio", "passed": false, "threshold": 1.0, "value": 4.666667, "treatment": 0.021, "control": 0.0045},
    {"name": "min_pass_rate_delta", "passed": true, "threshold": -0.05, "value": 0, "treatment": 1, "control": 1},
    {"name": "max_p95_wait_ratio", "passed": true, "threshold": 1.5, "value": 1.0, "treatment": 0.001, "control": 0.001}
  ],
  "metrics": {
    "control": {"verified_tasks": 2, "failed_tasks": 0, "cost_per_verified_task_usd": 0.0045, "pass_rate": 1, "p95_wait_seconds": 0.001},
    "treatment": {"verified_tasks": 2, "failed_tasks": 0, "cost_per_verified_task_usd": 0.021, "pass_rate": 1, "p95_wait_seconds": 0.001}
  },
  "assignments": {"explicit": 2, "auto_treatment": 0, "auto_control": 4, "auto_guardrail": 6}
}
```

Ограничения: ramping-расписания (постепенное увеличение доли treatment) и последовательных статистических тестов (CUPED/sequential testing) нет; guardrail-проверки — простые пороги по последнему окну; сессии, созданные явно с `context`, не блокируются guardrail-ом (он влияет только на auto-назначение).

### 2.15. Batch-планировщик (`POST /v1/batch-planner/plan`)

`next_task` жаден по построению: каждая сессия берёт лучшую задачу для себя в момент запроса. Batch-планировщик решает задачу глобально для «следующей волны»: какая сессия какую ready-задачу должна получить, чтобы максимизировать суммарный score с учётом контекста, способностей, лимитов и конфликтов.

```bash
curl -X POST http://127.0.0.1:8787/v1/batch-planner/plan \
  -H "Authorization: Bearer $CB_ADMIN_TOKEN" -H "Content-Type: application/json" \
  -d '{"pool_ids":["pool_backend"],"max_sessions":50,"max_tasks":200}'
```

Запрос (все поля опциональны): `pool_ids` (ограничить пулы), `session_ids` (конкретные сессии; иначе все активные сессии workspace, до `max_sessions`), `max_sessions` (1..200, default 50), `max_tasks` (1..1000, default 200). Ответ:

```json
{
  "generated_at": "2026-12-28T16:00:00Z",
  "policy": "batch_local_search_v0",
  "assignments": [
    {
      "session_id": "sess_a", "session_policy": "context",
      "agent_key": "backend-agent", "agent_name": "backend-agent-1",
      "task_id": "task_hot", "task_title": "Fix foo.go tests", "pool_id": "pool_backend",
      "score": 31.319, "fallback": false,
      "reason_codes": ["AFFINITY_HOT", "LOW_DELTA"],
      "estimated_new_context_tokens": 2100, "estimated_cost_usd": 0.0065
    },
    {"session_id": "sess_b", "task_id": "task_cold", "score": 95.0, "fallback": true,
     "reason_codes": ["FALLBACK_PRIORITY", "HIGH_VALUE"], "...": "..."}
  ],
  "summary": {
    "sessions_considered": 2, "slots": 2, "tasks_considered": 2,
    "assigned": 2, "unassigned_tasks": 0,
    "greedy_score": 126.319, "optimized_score": 126.319,
    "improvement": 0, "improvement_pct": 0,
    "swaps": 0, "replacements": 0, "passes": 0
  }
}
```

Как работает:

1. **Кандидаты.** Активные сессии (или `session_ids`), у которых есть хотя бы один пул с оставшейся ёмкостью: пул включён, подходит агенту по capability/model, `per_session_max_leases` и `max_active_leases` не исчерпаны; сессии с исчерпанным `hard_limit` бюджетом пропускаются. Ready-задачи берутся из этих пулов (`ORDER BY priority DESC, deadline_at, created_at`, до `max_tasks`).
2. **Матрица score.** Для каждой пары (сессия, задача) проверяются capability задачи, отсутствие `missing_must`-артефакта, `avoid_session_id`, path-локи активных lease. Delta и scoring v0 считаются как в `next_task`, включая locality gate; для сессий с политикой `baseline`/`shadow` используется fallback-ранжирование (как в реальной выдаче), для `context` — context scoring. Неподходящие пары имеют score `-1`.
3. **Ограничения.** Один слот на сессию — план назначает **одну следующую задачу** каждой сессии (волна), не более одной задачи на задачу-_id; суммарный лимит пула (`max_active_leases - active`) учитывается через `PoolCapacity`; задачи с пересекающимися `write_scope` не могут быть назначены одновременно (конфликт path-локов), как и при реальной выдаче.
4. **Оптимизация (`internal/batchplanner`, чистый Go без CP-SAT).**
   - **Greedy:** все допустимые пары сортируются по score desc (tie: session, task) и назначаются жадно;
   - **Local search:** итеративно (до 2×sessions+10 проходов, максимум 100) выполняются улучшающие **swaps** задач между занятыми слотами, **augmentation** пустого слота (перенос задачи из другой сессии + назначение неиспользуемой задачи донору) и **replacements** назначенной/пустой задачи на неиспользуемую, если суммарный score растёт. Ограничения пула и конфликты проверяются при каждом изменении.
5. **Preview only.** `plan` ничего не меняет: lease не создаются, задачи остаются `ready`, decision log не пишется. `summary` показывает `greedy_score`, `optimized_score`, `improvement_pct`, число свопов/замен и проходов.

Пример эффекта локального поиска (unit-тест): greedy берёт пару с максимальным score 10 и вынужденно вторую с 1 (итого 11), локальный поиск меняет назначение на 9 + 9 = **18**.

Ограничения текущей версии: план не резервирует задачи и не интегрирован в `next_task` (нужен отдельный dispatcher/apply-режим); один слот на сессию; эвристика локального поиска, а не точный min-cost flow/CP-SAT; MCP-инструмента для batch planner нет (только admin REST).

### 2.16. Dashboard (`GET /dashboard`)

В бинарник встроена веб-страница (`internal/dashboard`, один self-contained HTML без CDN и внешних зависимостей). Она не отдаёт admin-токен в HTML: оператор вводит токен в браузере (хранится в `sessionStorage`). Метрики читаются только через GET-эндпоинты, а раздел адаптеров умеет создавать/изменять/удалять pull-адаптеры через `/v1/adapters/pull`.

```text
http://127.0.0.1:8787/dashboard
```

Что показывает:
- **Hero-показатель «Сэкономлено токенов»:** только итоговое число из `/v1/metrics/savings` (`saved.estimated_total_tokens`) за выбранное окно, без таблиц сравнения; при недостатке данных — `—` и нейтральное пояснение, при отрицательной экономии фон меняется на красный.
- **Токены модели:** горизонтальные бары по `uncached_input`, `cache_read`, `cache_write`, `output`, всего токенов и токенов на задачу.
- **Адаптеры проектов:** таблица статических и DB-адаптеров (`/v1/adapters` + `/v1/adapters/pull`) со статусом, последним запуском и ошибками; форма добавления/редактирования (включая тип **OpenSpec** с локальным путём к проекту, §2.9.5), кнопки «Проверить», «Выключить/Включить», «Удалить» (§2.9.4).
- **Последние задачи и пулы:** распределение последних 100 задач по статусам, таблица последних задач, список пулов и их лимиты.
- **Управление:** admin-токен, окно (1 ч / 6 ч / 24 ч / 7 д / 30 д), фильтр по пулу; тёмная боковая панель и крупный hero-блок с числом сэкономленных токенов.

Безопасность: страница отдаётся с `Content-Security-Policy: default-src 'self'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'`, `X-Content-Type-Options: nosniff`, `Cache-Control: no-store`. Метрики запрашиваются только GET-запросами; мутации возможны только в разделе адаптеров (`/v1/adapters/pull`). Для доступа к API всё равно нужен admin-токен; для внешнего контура ставьте TLS/прокси.

### 2.17. Handoff / retire сессии (V2)

Когда контекст сессии переполняется или агент завершает крупный этап, сессию нужно «передать» свежему агенту: не тащить весь старый диалог, а передать компактное состояние со ссылками и версиями артефактов. `POST /v1/sessions/{sessionId}/handoff` делает это одной транзакцией.

```bash
curl -X POST http://127.0.0.1:8787/v1/sessions/$SID/handoff \\
  -H "Authorization: Bearer $SESSION_TOKEN" -H "Content-Type: application/json" \\
  -d '{"reason":"context window is getting full","notes":"tests pass; next: finish foo","evidence_refs":["repo://shop/foo.go#v1","test://go-test"]}'
```

Тело (`HandoffInput`, все поля опциональны кроме смысла):
- `reason` (≤1000), `notes` (≤4000), `evidence_refs` (≤50 строк по ≤1000);
- `retire_source` (default `true`) — закрыть исходную сессию (`status=closed`);
- `create_session` (default `true`) — создать сессию-преемника и вернуть её `session_token`;
- `revoke_leases` (default `false`) — разрешить закрытие/передачу с активными lease: они отзываются (`close_reason=session_handoff`), path-локи освобождаются, задачи возвращаются в `ready` (или `failed` при превышении `max_releases_per_task`);
- `carry_manifest` (default `false`) — перенести записи манифеста в новую сессию как «ссылки»: артефакт/версия/state/position/tokens сохраняются, `cache_confidence` умножается на `0.5`, потому что новая сессия ещё реально не читала эти артефакты;
- `context_window_tokens` / `reserved_output_tokens` — переопределить лимиты для новой сессии.

Ответ `201`:

```json
{
  "handoff": {
    "id": "handoff_...", "from_session_id": "sess_a", "to_session_id": "sess_b",
    "reason": "context window is getting full", "notes": "tests pass; next: finish foo",
    "evidence_refs": ["repo://shop/foo.go#v1", "test://go-test"],
    "summary": "Session sess_a handoff: context window is getting full",
    "created_at": "2026-12-28T16:30:00Z",
    "frame": {"id": "frame_1", "version": "v1", "prefix_hash": "sha256:abc"},
    "agent": {"key": "backend-agent", "name": "backend-agent-1", "capabilities": ["..."], "provider": "anthropic", "model": "claude-test"},
    "pool_ids": ["pool_backend"], "acl_subjects": ["team:backend"], "scheduler_policy": "context",
    "budget": {"limit_usd": 10, "spent_usd": 0.0045, "hard_limit": true},
    "manifest": {"revision": 2, "source": "snapshot", "used_tokens": 1800, "entries": [
      {"artifact_id": "art_...", "ref": "repo://shop/foo.go", "current_version": "v1",
       "version": "v1", "state": "in_context", "position": "prefix", "tokens": 1800,
       "cache_state": "hot", "cache_confidence": 0.9}
    ]},
    "completed_tasks": [
      {"task_id": "task_...", "title": "Fix foo", "status": "done", "pool_id": "pool_backend", "completed_at": "..."}
    ],
    "active_leases_revoked": 0
  },
  "source_session": {"id": "sess_a", "status": "closed", "closed_at": "...", "...": "..."},
  "new_session": {"session": {"id": "sess_b", "status": "active", "assignment_source": "handoff", "scheduler_policy": "context", "...": "..."}, "session_token": "cb_sess_..."}
}
```

Что попадает в пакет:
- `frame` (id/version/prefix_hash), `agent`, `pool_ids`, `acl_subjects`, `scheduler_policy`;
- `budget`: `limit_usd`, `spent_usd` (сумма usage), `hard_limit`;
- `manifest`: записи сессии с `ref`, `version` и `current_version` артефакта на момент handoff (это и есть версии артефактов; содержимое не копируется);
- `completed_tasks`: последние 10 `done`-задач, чей последний `completed` lease принадлежал этой сессии;
- `evidence_refs` и `notes` — явные ссылки/заметки оператора или агента. Содержимое артефактов в пакет не входит.

Семантика:
- **Активные lease.** По умолчанию handoff с активными lease возвращает `409 SESSION_LEASE_ACTIVE` со списком `active_lease_ids`. Если передан `revoke_leases=true`, lease отзываются так же, как при `POST /close` (path-локи освобождаются, задача возвращается в очередь). После этого пакет строится по обновлённому состоянию сессии.
- **Преемник.** Новая сессия получает `assignment_source="handoff"`, те же `agent`, `pool_ids`, `acl_subjects`, `frame`, `scheduler_policy`, `telemetry_mode` и бюджет; по умолчанию её манифест пуст (`manifest_revision=0`), при `carry_manifest=true` — ревизия 1 с половинной уверенностью кэша. `POST /handoff` не выдаёт новой сессии задачу: она сама вызывает `next_task`.
- **Закрытая сессия.** Повторный handoff закрытой сессии — `409 SESSION_CLOSED`. `retire_source=false` позволяет сделать fork-пакет (исходная сессия остаётся активной), `create_session=false` — только сохранить пакет.
- **Доступ.** Handoff доступен admin-токену и токену самой сессии (`AssertSessionAccess`). `GET /v1/handoffs/{id}` доступен admin и токенам source/replacement сессии; остальным — `404`. Пакет хранится в таблице `session_handoffs` (миграция `0006_session_handoffs.sql`), `GET` возвращает его без `summary`-обёртки: `{id, from_session_id, to_session_id, reason, created_at, package}`.

Ограничения: handoff не сжимает историю диалога и не генерирует LLM-summary (это делает агент/оператор в `notes`); версия `current_version` фиксируется в пакете на момент handoff, но не закрепляется за новой сессией как lease; автоматического решения «пора делать handoff» (по заполнению контекста) пока нет — это явный вызов API.

### 2.18. Экономия токенов: `GET /v1/metrics/savings`

Эндпоинт отвечает на вопрос «сколько токенов и денег сэкономила context-политика относительно baseline» за окно, используя те же группы verified-задач, что и `GET /v1/metrics/experiments`.

```bash
curl -H "Authorization: Bearer $CB_ADMIN_TOKEN" \
  "http://127.0.0.1:8787/v1/metrics/savings?from=2026-12-01T00:00:00Z&to=2026-12-29T00:00:00Z&pool_id=pool_backend"
```

Ответ:
```json
{
  "from": "...", "to": "...",
  "available": true,
  "reason_codes": [],
  "treatment": {"policy": "context", "verified_tasks": 10, "total_tokens": 54900, "tokens_per_verified_task": 5490, "cost_per_verified_task_usd": 0.007694},
  "control": {"policy": "baseline", "verified_tasks": 10, "total_tokens": 92000, "tokens_per_verified_task": 9200, "cost_per_verified_task_usd": 0.0121},
  "saved": {
    "tokens_per_task": 3710, "tokens_per_task_pct": 40.33,
    "estimated_total_tokens": 37100,
    "cost_per_task_usd": 0.004406, "cost_per_task_pct": 36.41,
    "estimated_total_cost_usd": 0.04406
  },
  "method": "saved = baseline - context; per-task deltas from verified tasks in window; total estimate applies the delta to context verified_tasks"
}
```

Правила:
- **Формула:** `tokens_per_task = baseline.tokens_per_verified_task − context.tokens_per_verified_task`; `total_tokens` — сумма `uncached_input + cache_read + cache_write + output` по usage-records verified-задач. Отрицательное значение означает, что context-политика потратила больше baseline (не скрывается и подсвечивается красным в UI).
- **Оценка total:** `saved_per_task × context.verified_tasks` — «сколько бы стоила та же выполненная context-работа на baseline»; это оценка по средним, а не парное сравнение одних и тех же задач.
- **Недостаточно данных:** `available=false`, `reason_codes` содержит `NO_CONTEXT_DATA` и/или `NO_BASELINE_DATA`, а все поля `saved` равны `null` (никаких фиктивных нулей). Context/baseline группы при этом всё равно возвращаются.
- **Где смотреть:** hero-показатель «Сэкономлено токенов» в дашборде (`/dashboard`, раздел 2.16; отображается только итоговое число без сравнения), сырой JSON — `/v1/metrics/savings`; также сводные отчёты/графики в `results/charts/comparison.md`, `eval/results/` и `pilot/results/`.

---

## 3. Тесты и результаты

```bash
cd go
make test          # go test -race -count=1 ./...
make results       # + coverage.html, test-results.txt, results/report.json, графики
```

Тесты используют отдельную БД `context_broker_go_test` на том же PostgreSQL (`localhost:54329`), создают её при отсутствии и очищают таблицы перед каждым тестом. Всего 76 тестов:

- `internal/domain/scoring_test.go` (7): пересечение path-локов и write scope; классификация context delta (available/refresh/new/optional); missing must-артефакт; предпочтение hot low-delta задачи холодной; priority fallback; blend эмпирического `p_success` (формула, снижение при плохой истории, игнорирование в fallback).
- `internal/config/learning_test.go` (1): `ParseLearnedPSuccess` — дефолты, blend, невалидные mode/prior/min_samples.
- `internal/httpapi/learning_test.go` (1): после 10 исходов (8 done / 2 failed) в bucket `(pool, anthropic/claude-test, small)` `GET /v1/metrics/p-success-model` отдаёт bucket с `eligible=true`; следующий `next_task` получает `LEARNED_PSUCCESS` и пересчитанный `p_success` в decision log; фильтр по пулу, `403` для session-токена.
- `internal/httpapi/scheduler_test.go` (6): hot vs cold + lease limit; locality gate fallback; long-poll с пробуждением; `WAIT_TIMEOUT`; сериализация write scope и освобождение после release; `must_refresh` и инвалидация манифеста после complete.
- `internal/httpapi/leases_test.go` (6): идемпотентный replay `next_task`/`complete_task`; evidence и `LEASE_NOT_ACTIVE`; heartbeat cap; sweeper + `LEASE_EXPIRED` + новый fencing token; mechanical/approach retry и `max_failures`; release и `TOO_MANY_RELEASES`; external verification (submitted → passed/failed, requeue, `VERIFICATION_NOT_PENDING`).
- `internal/httpapi/context_test.go` (1): pinned-версия, явная версия, diff, excerpt, обязательный `since_version`.
- `internal/httpapi/security_test.go` (5): изоляция session-токенов, ACL, admin-эндпоинты; source/revision ограничения манифеста, events; close с active lease и revoke; hard budget; зависимости, unblock и циклы.
- `internal/httpapi/mcp_test.go` (2): реальный MCP-клиент SDK через Streamable HTTP — `tools/list`, `peek_next`, `next_task` + replay, `get_context`, ACL-отказ, `complete_task` без/с evidence + replay, `report_usage`, манифест; отказ без токена и с admin-токеном.
- `internal/httpapi/standalone_mcp_test.go` (1): отдельный `MCPHandler` на `/v1/mcp` и `/mcp` (401 без токена, 403 для admin, 8 инструментов, `peek_next`), а также MCP-сервер, созданный по session-токену для stdio (проверяется через in-memory transport: `tools/list` и `next_task`); отказ для admin/невалидного токена.
- `internal/batchplanner/batchplanner_test.go` (5): greedy + локальный поиск (свопы, заполнение пустого слота через донора, ineligible-пары), лимиты пулов, конфликты задач, пустой вход.
- `internal/httpapi/batch_planner_test.go` (2): план сопоставляет hot-задачу сессии с горячим манифестом и холодную — сессии без контекста, ничего не лизует и не пишет решений; учитывает write-scope конфликты, ёмкость пула, фильтр `session_ids`, валидацию и `403` для session-токена.
- `internal/httpapi/dashboard_test.go` (1): `GET /dashboard` и `/dashboard/` отдают HTML с CSP, без admin-токена в разметке, содержат вызовы read-only метрик/экспериментов; POST не проходит.
- `internal/httpapi/handoff_test.go` (3): handoff создаёт replacement-сессию с `assignment_source=handoff`, сохраняет frame/agent/manifest/completed_tasks/budget/notes/evidence, закрывает source и кладёт `ready`-задачу нетронутой; fork с `carry_manifest=true` переносит манифест с `confidence×0.5` и не меняет исходный, пакет-only режим, валидация; активный lease блокирует handoff (`409`), с `revoke_leases=true` lease отзывается, задача возвращается в `ready`, а `create_session=false` не создаёт преемника.
- `internal/httpapi/savings_test.go` (2): context (1100 токенов, CVT $0.0045) vs baseline (4400 токенов, CVT $0.018) → `available=true`, saved 3300 токенов/задачу (75%), total 3300, CVT saved $0.0135; пустое окно → `NO_CONTEXT_DATA`+`NO_BASELINE_DATA` и null-поля; только context → `NO_BASELINE_DATA`; невалидное окно `422`, session-токен `403`.
- `internal/httpapi/prefetch_test.go` (1): prefetch при активном lease и `per_session_max_leases=1` обходит лимит lease и собственный write-lock, отдаёт следующие задачи и объединённый `prefetch` (`read/must`), не меняет задачи/lease/decisions; `limit`, доступ (admin/чужая сессия), `no_task` на пустом пуле, `409` на закрытой сессии.
- `internal/httpapi/audit_test.go` (2): audit log пишет успешные admin-мутации (pool/session/task), не пишет GET/ошибки/session next-task, отдаёт курсорную пагинацию, фильтры и `403` для session-токена; retention dry-run не удаляет, реальный прогон удаляет старые decisions/usage/audit и истёкшие idempotency-ключи, сохраняет свежие audit-записи, валидирует дни и права.
- `internal/httpapi/additional_test.go` (5): `IDEMPOTENCY_CONFLICT` и несовпадение header/body ключей; cancel с отзывом lease; конфликт версий артефакта и version meta; агрегация метрик (CVT, pass/rework rate, токены, assurance/fairness, фильтры); auth/ошибки/валидация/`If-Match`/revision.
- `internal/httpapi/concurrency_test.go` (1): 15 одновременных `next_task` с разными ключами (больше размера основного пула БД) и 12 одновременных запросов с одним ключом — проверка отсутствия взаимной блокировки lock-пула, уникальности lease и корректного replay.
- `internal/adapters/adapters_test.go` (4): дефолты и валидация конфига pull-адаптеров, загрузка inline/файла, разрешение путей `field_map` (включая индексы массивов), маппинг элемента фида с `defaults`, авто-`external_id` и числовыми ID.
- `internal/adapters/openspec_test.go` (1): парсер OpenSpec — открытые `- [ ]` из `openspec/changes/*/tasks.md`, пропуск `- [x]` и `archive/`, `external_id` с номером/`lineN`, goal с section+proposal, metadata, путь к корню и к каталогу `openspec/`, ошибка отсутствующего пути; нормализация `type=openspec` (path обязателен, url/method/headers не нужны).
- `internal/adapters/connectors_test.go` (3): дефолты/валидация коннекторов (метод, source, tasks_path, встроенный GraphQL для Linear, POST body); маппинг GitHub/Jira (ADF)/Linear/Sentry в `ExternalTaskInput` (id, url, goal, priority, metadata) и пропуск GitHub PR; fetch через httptest с проверкой пути, метода, тела и заголовков для всех четырёх провайдеров.
- `internal/httpapi/adapters_test.go` (2): HTTP push — создание/обновление по `(source, external_id)`, независимость источников, `unchanged` для leased/cancelled без перезаписи, внешняя отмена с отзывом lease, валидация/авторизация, батч с частичными ошибками, `GET /v1/adapters`; HTTP pull — импорт фида с `field_map`/`defaults`, идемпотентный повторный опрос без revision bump, устойчивость к битому элементу, ошибка авторизации у источника, фоновый `Manager` и статус адаптера через `GET /v1/adapters`.
- `internal/httpapi/pull_adapters_test.go` (3): CRUD DB-адаптеров — нормализация коннекторов, `headers_set` без утечки секрета, сохранение заголовков при `PUT` без `headers`, очистка `{}`, конфликт имени/валидация/404 для пула/403 для session-токена; управляемый адаптер в `Manager` — disabled не стартует, `run` импортирует идемпотентно, включение запускает фоновый поллер и подхватывает новые элементы, удаление убирает адаптер из статусов и сохраняет задачи; OpenSpec-адаптер через API/Manager импортирует открытые задачи с metadata/goal, автоматически матчит упомянутый в задаче файл с зарегистрированным артефактом и добавляет `context_needs`+`write_scope`, повторный `/run` после добавления пункта даёт `created=1, unchanged=2`, путь обязателен (`422`).
- `internal/service/hooks_test.go` (2): маппинг `file_path + repo_root + repo_ref` → ref артефакта (включая Windows-пути, относительные пути, пути вне checkout) и классификация хостов/инструментов (`PostToolUse`/`post_tool_use`, read/write/edit, action override).
- `internal/codegraph/codegraph_test.go` (2): индексация импортов Go/Python/JS/TS, test links, git co-change (реальный временный git-репозиторий), профилирование seeds по `write_scope`/тексту/префиксу, BFS глубины 2, confidence/порядок, `min_confidence`/`max_needs`, внешние symbol-рёбра.
- `internal/codegraph/treesitter_test.go` (1): tree-sitter `reference`-рёбра между файлами Go/Python/TS/TSX/JS/Java (включая same-package Go без импорта и Java), устойчивость к синтаксической ошибке, профилирование по новым рёбрам; `semantics_test.go` (2): правила разрешения (1/2/>2 определений, экспорт, same-file, cross-language, агрегация символов); `tsindex/tsindex_test.go` (8): извлечение определений/ссылок по языкам, object-literal methods не считаются определениями, устойчивость к syntax errors, stub без CGO.
- `internal/httpapi/experiment_auto_test.go` (2): auto-назначение 50/50 (`auto_treatment`→`context`, `auto_control`→`baseline`), явные сессии остаются `explicit`, `GET /v1/experiments/status` в фазе `collecting`; guardrail-блокировка treatment при `CVT_ratio > max_cvt_ratio`, проверка `checks`/`metrics`, новые auto-сессии получают `baseline` + `auto_guardrail`, счётчики `assignments`.
- `internal/httpapi/experiments_test.go` (1): три группы (`context`/`baseline`/`shadow`) с разными исходами задач, проверка CVT/pass/rework/tokens/decisions, shadow agreement (1 совпадение, 1 расхождение, `agreement_rate=0.5`, рекомендованные/выданные задачи и их `done`), фильтр `pool_id`, `422` на невалидное окно и `403` для session-токена.
- `internal/httpapi/shadow_test.go` (2): shadow-сессия получает baseline-задачу (priority 95) при залогированной context-рекомендации (hot priority 55, `AFFINITY_HOT`/`LOW_DELTA`, components, 0 новых токенов), `baseline` и `context` группы, отсутствие `recommendation` вне shadow, `peek_next` в shadow строит preview по baseline и логирует рекомендацию без создания lease, отказ на невалидную `scheduler_policy`.
- `internal/httpapi/codegraph_test.go` (1): `POST /v1/code-graph/build` (включая не-git checkout), `GET /edges` с фильтрами и счётчиками, ручные рёбра и валидация, `auto_profile` при создании задачи и через push-адаптер, preview/apply профиля, `409 TASK_LEASED` для leased-задачи, ошибки валидации и `403` для session-токена.
- `internal/httpapi/hooks_test.go` (1): ingest-токен (доступ только к телеметрии, `403` на `next_task`/пулы/`context`), hooks-адаптер (Read → `artifacts_seen`, Edit → `artifact_written`, usage → бюджет, `PreCompact` → `compaction`, `ignored`/`unmatched`), доверие источников (ingest `hooks`/`gateway` vs session `self_report` с confidence 0.4 и `AFFINITY_FRESH` вместо `AFFINITY_HOT`), изоляция сессий и валидация.

Артефакты прогона лежат в `../results`:

- `test-results.txt` — полный вывод `go test -race -count=1 -v ./...`;
- `coverage-summary.txt`, `coverage.out`, `coverage.html` — покрытие;
- `test-summary.md` — сводка по тестам, покрытию и сценарию;
- `report.json`, `index.html` — данные и галерея демо-сценария (2 пула, 8 задач, 2 агента, 7 решений, метрики);
- `charts/*.svg` и `*.png`:
  - `tasks_by_status` — распределение задач пула по статусам;
  - `pool_tasks` — какие задачи были в каждом пуле: приоритет, ценность, попытки, ошибки, режим верификации;
  - `decision_candidates` — кандидаты и оценки в decision log (почему выбрана задача, где сработал locality gate);
  - `score_breakdown` — компоненты scoring v0 для первого решения (hot vs холодные альтернативы);
  - `metrics_dashboard` — сводные метрики и токены.

---

## 4. Отличия от TypeScript-реализации и ограничения

- **Конфиг только из env.** `dotenv` не подключён: `.env` не читается автоматически (переменные можно экспортировать вручную или через Makefile). Имена и дефолты совпадают.
- **`CB_ALLOWED_HOSTS` / `CB_ALLOWED_ORIGINS`** парсятся в конфиг, но DNS-rebinding/CORS-проверки Express-обвязки в Go MVP не реализованы (эндпоинты рассчитаны на локальный/внутренний контур).
- **MCP SDK stateful.** Используется `mcp.NewStreamableHTTPHandler` официального Go SDK; сервер создаётся на MCP-сессию и привязан к session-токену. В отличие от TS, где также проверяется `authInfo`, здесь дополнительно ведётся карта владельцев `Mcp-Session-Id` (растёт на число MCP-сессий; в MVP без TTL-очистки). В `cmd/cb-mcp` добавлен stdio-транспорт (в TS-версии его не было; спека допускает его для локальной разработки).
- **Унифицированный diff** для `get_context(mode=diff)` написан без внешней зависимости: построчный LCS с 2 строками контекста. Он читаем для агента, но не обязан байт-в-байт совпадать с `diff.createPatch` из npm-пакета `diff`.
- **Строгая валидация REST** реализована вручную (неизвестные поля, диапазоны, enum’ы, обязательные поля) и покрывает контракт; сообщения `issues[].code` могут отличаться от Zod-кодов.
- **Глобальный advisory lock планировщика** (`742001`) — как в TS; это узкое место для very high throughput, но гарантирует атомарность выдачи в MVP.
- **`POST /v1/pools/{id}` PATCH с `budget`:** объект `budget` заменяется целиком (как в TS), `monthly_limit_usd` без поля сбрасывается в `null`.
- **Миграции:** Go-раннер записывает имена файлов (`0001_init.sql`), но распознаёт zero-padding алиасы (`001_init.sql`) в `schema_migrations`, поэтому одна БД может использоваться и TS-, и Go-сервером без повторного применения схемы.
- **Метрики:** `stale_context_incidents` и `conflict_incidents` всегда `0` — заглушки контракта, как и в TS.
- **Экономия токенов (`GET /v1/metrics/savings` и блок дашборда) добавлена в Go-версию**: это сравнение средних verified-задач context vs baseline за окно (total — оценка `per_task × context.verified_tasks`), а не парное сравнение одних и тех же задач; при отсутствии baseline возвращается `available=false` без чисел.
- **Эмпирическая модель p_success (FR-59) добавлена только в Go-версию**: bucket-статистика с beta-binomial сжатием к правилу, по умолчанию `off`; ranked model/contextual bandit и exploration не реализованы.
- **Shadow / baseline политики, отчёт эксперимента и auto A/B с guardrails добавлены только в Go-версию** (в TS-эталоне их нет). Auto-разбиение включается только явным `scheduler_policy="auto"` и `CB_EXPERIMENT_CONFIG`; ramp-расписания и последовательных статтестов нет, guardrail-пороги применяются к последнему окну и влияют только на новые auto-сессии (явные `context`-сессии не блокируются). В shadow-режиме рекомендация не возвращается агенту в `next_task`, только в decision log и `GET /v1/metrics/experiments`; рекомендованные/выданные задачи в отчёте оцениваются по их текущему статусу (`done`/нет), а не по моменту завершения внутри окна.
- **Batch-планировщик добавлен только в Go-версию** (в TS-эталоне его нет). Это preview-эвристика (greedy + локальный поиск) на одну «волну» (одна задача на сессию), без резервирования/apply и без интеграции в `next_task`; точный min-cost flow/CP-SAT не реализован.
- **Handoff/retire добавлен в Go-версию** (в TS-эталоне его нет): пакет — компактное состояние (frame, версии артефактов, последние задачи, бюджет, заметки/ссылки), без сжатия диалога и без LLM-саммари; автозапуск по заполнению контекста не реализован.
- **Граф кода и автопрофиль добавлены только в Go-версию** (в TS-эталоне их нет). Встроенный индексатор сочетает эвристики (импорты Go/Python/JS/TS, test links по именам, git co-change) и tree-sitter (Go/Python/JS/TS/TSX/Java) для `reference`-рёбер; LSP/SCIP не запускаются, их рёбра импортируются через `POST /v1/code-graph/edges`. Tree-sitter не делает type resolution и требует CGO при сборке (без CGO работает остальная эвристика). Профиль — рекомендация с confidence, а не замена ручному `context_needs`; `auto_profile` по умолчанию выключен.
- **Hooks/gateway адаптер и ingest-токен добавлены только в Go-версию** (в TS-эталоне их нет). Адаптер generic: эвристики распознавания инструментов покрывают распространённые имена (`Read`, `Edit`, `Write`, `MultiEdit`, `apply_patch`, ...), для остальных инструментов используйте явные `action`/`artifact_*`; реальные метрики prompt cache провайдера по-прежнему не считываются (cache_state — заявленный хук), автоматической настройки хуков в Claude Code/OpenHands нет — хук настраивается на стороне harness.
- **Адаптеры задач добавлены только в Go-версию** (в TS-эталоне их нет). Реализованы generic HTTP push и HTTP pull, встроенные коннекторы GitHub Issues, Jira, Linear и Sentry (маппинг полей, приоритетов и метаданных; 2.9.3), DB-managed pull-адаптеры, добавляемые через API/UI с динамическим запуском/остановкой поллеров (2.9.4; без leader-election между репликами), и локальный OpenSpec-адаптер, читающий `openspec/changes/*/tasks.md` (2.9.5; только открытые `- [ ]`, без авто-отмены отмеченных задач). Двусторонней синхронизации статусов (кроме `cancel` и обновления очереди) нет; пагинация и rate-limit/retry провайдеров не реализованы — коннектор делает один запрос за тик и импортирует то, что вернул провайдер. Push-эндпоинты используют admin-токен (отдельного ingest-токена `cb_ing_` пока нет). Pull-адаптеры работают в процессе `cmd/context-broker`; при нескольких репликах они опрашивают источник параллельно (это безопасно благодаря upsert по `(source, external_id)`, но создаёт лишние запросы). Автоматической отмены задач, исчезнувших из фида, нет — для этого нужно явно вызвать `POST /v1/adapters/http/tasks/cancel`.
- **Не входит в MVP** (согласно промпту): UI/дашборд, batch-планировщик, ML/bandit, handoff/retire, prefetch, OAuth/SSO, перенос `eval/` и `pilot/` на Go.

---

## 5. Структура каталога `go/`

```text
go/
├── go.mod / go.sum
├── Makefile
├── README.md
├── adapters.example.json       # пример конфигурации HTTP pull-адаптеров
├── migrations/                 # 0001_init.sql … 0004_shadow_policy.sql, 0005_assignment_source.sql + embed.go
├── scripts/render-charts.sh    # SVG → PNG через headless Chrome (если установлен)
├── scripts/make-summary.py     # генерация results/test-summary.md
├── cmd/
│   ├── context-broker/         # основной сервер (REST + MCP /v1/mcp)
│   ├── cb-mcp/                 # отдельный MCP-сервер: Streamable HTTP или stdio
│   ├── cb-migrate/             # применение миграций
│   ├── cb-smoke/               # дымовой REST + MCP прогон
│   └── cb-report/              # демо-сценарий и графики
└── internal/
    ├── adapters/               # Source, HTTPConfig, HTTPPoller, Manager (pull-адаптеры)
    ├── batchplanner/           # чистый greedy + локальный поиск назначения задач сессиям
    ├── codegraph/              # индексатор импортов/тестов/git co-change + Profile()
    ├── service/hooks.go        # ProcessHooks: hooks/gateway телеметрия → context events/usage
    ├── apperr/                 # коды и HTTP-статусы ошибок, JSON-конверт
    ├── config/                 # env-конфиг
    ├── db/                     # пул, транзакции, миграции
    ├── domain/                 # типы, локи, scoring, context delta, рендер
    ├── notify/                 # long-poll пробуждения
    ├── httpapi/                # REST-роуты, валидация, MCP
    └── service/                # вся прикладная логика и транзакции
```
