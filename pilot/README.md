# Real-agent pilot

Мини-бенчмарк на реальном агенте (Claude Code CLI) для проверки эффекта Context Broker на реальных токенах и реальном pass rate.

## Запуск

Нужны: авторизованный `claude` CLI, запущенный Postgres (`npm run db:up`).

```bash
# один прогон (seed по умолчанию 1); тратит токены и время
CB_PILOT_CONFIRM=1 npm run pilot:real -- --seed=1

# агрегировать все pilot/results/hard/real-agent-seed-*.json,
# построить таблицы, HTML и график
npm run pilot:report
```

- Один seed запускается командой `CB_PILOT_CONFIRM=1 npm run pilot:real -- --seed=N`; агрегат — `npm run pilot:report` (по умолчанию читает `pilot/results/hard/`; можно указать `--dir=...`).
- `--seed` меняет распределение приоритетов A/B/C/D между модулями (seed 1 — канонический). Каждый прогон создаёт `pilot/results/hard/real-agent-seed-<n>.md/.json`; `pilot:report` собирает `real-agent-summary.*`, `real-agent-report.html`, `real-agent-chart.png/.svg`.
- Предыдущий простой бенчмарк (4 модуля × 2 задачи) лежит в `pilot/results/` (без подпапки `hard`) и агрегируется через `npm run pilot:report -- --dir=pilot/results`.

## Что происходит в одном прогоне

- Репозиторий: `src/common.js` (`normalizeName`, `nameTokens`, `titleCase`) + 4 модуля `src/m0.js..src/m3.js`, по 4 задачи на модуль (`greet` → `farewell` → `initials` → `formatProfile`), всего 16 задач на плечо.
- Задачи усложняются по цепочке: `initials` требует разбиения по пробелам/дефисам, `formatProfile` комбинирует `titleCase`, `initials`, `greet`, `farewell`, `badge` и `formal`.
- Приоритеты четырёх ступеней образуют непересекающиеся полосы A > B > C > D; внутри каждой полосы порядок модулей перемешивается seed’ом.
- Скрытый верификатор кумулятивный: каждая следующая задача проверяет и предыдущие функции модуля.
- 2 агента на плечо, у каждого своя постоянная сессия Claude Code; рабочая копия репозитория общая.
- Плечи чередуются по шагам (baseline шаг → broker шаг), чтобы прогрев prompt-кэша был симметричным.
- Baseline: priority-очередь; агенту передаются цель, критерии, ограничения и список нужных файлов.
- Broker: harness вызывает REST `next_task` / `complete_task` / `fail_task`, синхронизирует манифест контекста и передаёт агенту компактный `context_delta` hint. Агент в этом пилоте не вызывает MCP-инструменты напрямую.
- После каждой попытки скрытый Node-верификатор проверяет поведение; изменения вне разрешённого файла отклоняются и откатываются. Провал → у задачи остаётся попытка (до `max_failures=2`).
- Стоимость и токены берутся из JSON-ответа Claude Code (`total_cost_usd`, `usage`, `num_turns`).

## Ограничения

Один seed = один прогон на 16 задач/плечо; это pilot, а не статистически мощный бенчмарк. Подробности и результаты — в `../docs/EVALUATION.md`, агрегаты — в `results/hard/`.
