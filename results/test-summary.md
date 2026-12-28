# Context Broker (Go) — результаты проверки

- Дата прогона: `2026-12-28T14:31:10Z`
- Команды: `make results` (= `go test -race -count=1 -v ./...`, coverage-прогон, `cb-report`)
- Итог: **41 тестов пройдено, 0 провалено**
- Покрытие (`-coverpkg=./...`): **60.5%**
- Полный лог: [`test-results.txt`](test-results.txt), покрытие: [`coverage-summary.txt`](coverage-summary.txt), [`coverage.html`](coverage.html), данные сценария: [`report.json`](report.json), галерея: [`index.html`](index.html)

## Пройденные тесты

| # | Тест | Время, с |
|---:|---|---:|
| 1 | `TestNormalizeConfigDefaultsAndValidation` | 0.00 |
| 2 | `TestLoadConfigInlineAndFile` | 0.00 |
| 3 | `TestValueAtPath` | 0.00 |
| 4 | `TestMapItemFieldMapDefaultsAndAutoID` | 0.00 |
| 5 | `TestLockKeysOverlap` | 0.00 |
| 6 | `TestWriteScopeConflicts` | 0.00 |
| 7 | `TestBuildContextDelta` | 0.00 |
| 8 | `TestBuildContextDeltaMissingMustArtifact` | 0.00 |
| 9 | `TestScoringPrefersHotLowDelta` | 0.00 |
| 10 | `TestScoringFallback` | 0.00 |
| 11 | `TestHTTPPushAdapterUpsertLifecycle` | 0.17 |
| 12 | `TestHTTPPullAdapterImportsFeedAndManagerStatus` | 0.10 |
| 13 | `TestIdempotencyConflictAndKeyMismatch` | 0.10 |
| 14 | `TestCancelTaskRevokesLease` | 0.09 |
| 15 | `TestArtifactVersionConflictAndMeta` | 0.04 |
| 16 | `TestMetricsSummaryAggregatesCompletedAndFailedTasks` | 0.13 |
| 17 | `TestAuthErrorsValidationAndIfMatch` | 0.04 |
| 18 | `TestGetContextPinnedVersionDiffAndExcerpt` | 0.07 |
| 19 | `TestIngestTokenAndHooksTelemetryAdapter` | 0.09 |
| 20 | `TestLeaseIdempotencyEvidenceAndReplay` | 0.07 |
| 21 | `TestHeartbeatCapsAtMaxExpires` | 0.04 |
| 22 | `TestSweeperExpiresLeaseAndFencesNextAttempt` | 1.23 |
| 23 | `TestFailRetriesMechanicalSameSessionAndAvoidsAfterApproach` | 0.09 |
| 24 | `TestReleaseDoesNotCountAsFailureAndFailsAfterTooMany` | 0.11 |
| 25 | `TestExternalVerificationFlow` | 0.18 |
| 26 | `TestMCPToolsetAndFullWorkflow` | 0.19 |
| 27 | `TestMCPRejectsMissingAndAdminTokens` | 0.01 |
| 28 | `TestSchedulerPrefersHotLowDeltaThenLeaseLimit` | 0.10 |
| 29 | `TestSchedulerLocalityGateFallsBackToPriority` | 0.07 |
| 30 | `TestSchedulerLongPollWakesOnTaskCreation` | 0.35 |
| 31 | `TestSchedulerWaitTimeoutReturnsNoTask` | 1.04 |
| 32 | `TestSchedulerSerializesWriteScopesAndReleasesLocks` | 0.08 |
| 33 | `TestSchedulerMustRefreshOutdatedVersionAndInvalidatesOnCompletion` | 0.05 |
| 34 | `TestIsolatesSessionTokensAndEnforcesArtifactACLs` | 0.06 |
| 35 | `TestManifestSourceRestrictionsAndRevisionChecks` | 0.05 |
| 36 | `TestCloseSessionBlocksActiveLeaseAndRevokesOnRequest` | 0.08 |
| 37 | `TestSessionBudgetExhausted` | 0.04 |
| 38 | `TestDependenciesBlockUnblockAndRejectCycles` | 0.06 |
| 39 | `TestStandaloneMCPHandlerAndSessionServer` | 0.11 |
| 40 | `TestDeriveArtifactRef` | 0.00 |
| 41 | `TestHookAndToolClassification` | 0.00 |

## Пакеты

| Пакет | Результат |
|---|---|
| `internal/domain` | ok — unit-тесты path-locks, context delta, scoring v0 |
| `internal/httpapi` | ok — интеграционные REST/MCP-тесты на реальном PostgreSQL и Streamable HTTP (включая standalone MCP-сервер и stdio-подобный transport) |
| остальные пакеты | собираются; покрываются через `-coverpkg=./...` |

## Демо-сценарий: что было в пулах

Workspace: `ws_report_1798468270436213000`

### Пулы

| Пул | Fairness group | Max active leases | Статусы задач |
|---|---|---:|---|
| backend-core | platform | 4 | done: 3, failed: 1, ready: 1 |
| data-pipeline | data | 2 | cancelled: 1, done: 1, ready: 1 |

### Задачи

| Пул | Задача | Статус | Priority | Value | Попытки | Ошибки | Верификация |
|---|---|---|---:|---:|---:|---:|---|
| backend-core | Fix flaky handler test | `done` | 98 | 2.5 | 2 | 1 | evidence |
| backend-core | Integrate legacy importer | `failed` | 97 | 1.5 | 1 | 1 | evidence |
| backend-core | Refactor bar module | `ready` | 95 | 4 | 0 | 0 | evidence |
| backend-core | Refresh architecture doc | `done` | 60 | 2 | 1 | 0 | external |
| backend-core | Write foo tests | `done` | 55 | 3 | 1 | 0 | evidence |
| data-pipeline | Migrate orders table | `done` | 80 | 5 | 1 | 0 | evidence |
| data-pipeline | Backfill legacy rows | `cancelled` | 70 | 2 | 0 | 0 | evidence |
| data-pipeline | Verify orders migration | `ready` | 60 | 3 | 0 | 0 | evidence |

### Решения планировщика

| # | Сессия | Результат | Выбрана | Fallback | Reason codes | Топ-кандидаты (score) |
|---:|---|---|---|---|---|---|
| 1 | backend-agent-1 | leased | Write foo tests | False | AFFINITY_HOT, LOW_DELTA | ★Write foo tests (31.32), Refresh architecture doc (24.59), Fix flaky handler test (19.20) |
| 2 | backend-agent-1 | leased | Refresh architecture doc | False | LOW_DELTA | ★Refresh architecture doc (24.59), Fix flaky handler test (19.20), Integrate legacy importer (11.52) |
| 3 | backend-agent-1 | leased | Fix flaky handler test | True | FALLBACK_PRIORITY, HIGH_VALUE, LOCALITY_GATE_FALLBACK | ★Fix flaky handler test (98.00), Integrate legacy importer (97.00), Refactor bar module (95.00) |
| 4 | backend-agent-1 | leased | Fix flaky handler test | True | FALLBACK_PRIORITY, HIGH_VALUE, LOCALITY_GATE_FALLBACK | ★Fix flaky handler test (98.00), Integrate legacy importer (97.00), Refactor bar module (95.00) |
| 5 | backend-agent-1 | leased | Integrate legacy importer | True | FALLBACK_PRIORITY, HIGH_VALUE, LOCALITY_GATE_FALLBACK | ★Integrate legacy importer (97.00), Refactor bar module (95.00) |
| 6 | data-agent-1 | leased | Migrate orders table | True | FALLBACK_PRIORITY, HIGH_VALUE | ★Migrate orders table (80.00), Backfill legacy rows (70.00) |
| 7 | data-agent-1 | preview | — | True | FALLBACK_PRIORITY | Verify orders migration (60.00) |

### Метрики (`GET /v1/metrics/summary`)

- `verified_tasks`: 4
- `total_cost_usd`: 0.14736
- `cost_per_verified_task_usd`: 0.03684
- `pass_rate`: 0.8
- `rework_rate`: 0.25
- `p95_wait_seconds`: 0.023
- `tokens`: uncached_input=5100, cache_read=85200, cache_write=2400, output=6500
- `tokens_per_verified_task`: 24800
- `by_assurance`: evidence: 3 задач, $0.04302/task, external: 1 задач, $0.0183/task
- `fairness_groups`: data: 1 задач, p95 wait 0.003s, platform: 3 задач, p95 wait 0.023s
- `stale_context_incidents`: 0, `conflict_incidents`: 0 (MVP-заглушки контракта)

## Графики

| Файл | Что показывает |
|---|---|
| [`charts/tasks_by_status.png`](charts/tasks_by_status.png) ([SVG](charts/tasks_by_status.svg)) | Сколько задач в пулах находится в каждом статусе после сценария. |
| [`charts/pool_tasks.png`](charts/pool_tasks.png) ([SVG](charts/pool_tasks.svg)) | Задачи каждого пула: статус, priority-бар, value, попытки, ошибки, пересечение с контекстом. |
| [`charts/decision_candidates.png`](charts/decision_candidates.png) ([SVG](charts/decision_candidates.svg)) | Кандидаты и их score по каждому решению: hot-задача выигрывает у cold, затем срабатывает locality gate → priority fallback. |
| [`charts/score_breakdown.png`](charts/score_breakdown.png) ([SVG](charts/score_breakdown.svg)) | Компоненты scoring v0 первого решения: value, p_success, cost_add/carry/compute/rework, risk_penalty. |
| [`charts/metrics_dashboard.png`](charts/metrics_dashboard.png) ([SVG](charts/metrics_dashboard.svg)) | Сводка метрик: CVT, pass rate, rework rate, p95 ожидания, токены, assurance и fairness groups. |

## Хронология сценария

| Шаг | Действие | Задача | Статус |
|---|---|---|---|
| `session` | backend-agent-1 starts with hot foo@v1 and stale docs@v1 in manifest | — | `active` |
| `a:next-1` | hot context task wins over higher-priority cold task | Write foo tests | `leased` |
| `a:complete-1` | evidence tests passed; usage recorded; foo.go manifest entries invalidated | Write foo tests | `done` |
| `a:next-2` | must_refresh docs@v1 -> v2 beats fallback candidates | Refresh architecture doc | `leased` |
| `a:complete-2` | external verification mode -> lease submitted, task verification_pending | Refresh architecture doc | `verification_pending` |
| `verify` | admin passes external verification -> task done | Refresh architecture doc | `done` |
| `a:next-3` | no affinity left -> locality gate fallback picks priority | Fix flaky handler test | `leased` |
| `a:fail-1` | mechanical failure -> retry same session, failures=1 | Fix flaky handler test | `ready` |
| `a:complete-4` | retry succeeded on attempt 2 (rework) | Fix flaky handler test | `done` |
| `a:next-5` | next fallback candidate by priority | Integrate legacy importer | `leased` |
| `a:fail-5` | max_failures=1 reached -> task failed (MAX_FAILURES_REACHED) | Integrate legacy importer | `failed` |
| `b:next-1` | only dependency-free ready task is leased | Migrate orders table | `leased` |
| `b:complete-1` | completion unblocks dependent task Verify orders migration | Migrate orders table | `done` |
| `cancel` | Backfill task cancelled by admin | Backfill legacy rows | `cancelled` |
