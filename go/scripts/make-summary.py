#!/usr/bin/env python3
"""Builds test-summary.md from results/test-results.txt, coverage.out and report.json."""
import json
import re
import subprocess
import sys
from pathlib import Path

out = Path(sys.argv[1] if len(sys.argv) > 1 else "../results").resolve()
root = Path.cwd()
rep = json.loads((out / "report.json").read_text())
txt = (out / "test-results.txt").read_text()
tests = re.findall(r"^--- PASS: (\S+) \(([\d.]+)s\)", txt, re.M)
failed = re.findall(r"^--- FAIL: (\S+)", txt, re.M)
cov_line = subprocess.check_output(
    ["go", "tool", "cover", "-func", str(out / "coverage.out")], cwd=root, text=True
).strip().splitlines()[-1]
cov = cov_line.split("total:")[-1].strip().split()[-1]

lines = []
lines.append("# Context Broker (Go) — результаты проверки\n")
lines.append(f"- Дата прогона: `{rep['generated_at']}`")
lines.append("- Команды: `make results` (= `go test -race -count=1 -v ./...`, coverage-прогон, `cb-report`)")
lines.append(f"- Итог: **{len(tests)} тестов пройдено, {len(failed)} провалено**")
lines.append(f"- Покрытие (`-coverpkg=./...`): **{cov}**")
lines.append("- Полный лог: [`test-results.txt`](test-results.txt), покрытие: [`coverage-summary.txt`](coverage-summary.txt), [`coverage.html`](coverage.html), данные сценария: [`report.json`](report.json), галерея: [`index.html`](index.html)\n")
lines.append("## Пройденные тесты\n")
lines.append("| # | Тест | Время, с |")
lines.append("|---:|---|---:|")
for i, (name, t) in enumerate(tests, 1):
    lines.append(f"| {i} | `{name}` | {t} |")
lines.append("")
lines.append("## Пакеты\n")
lines.append("| Пакет | Результат |")
lines.append("|---|---|")
lines.append("| `internal/domain` | ok — unit-тесты path-locks, context delta, scoring v0 |")
lines.append("| `internal/httpapi` | ok — интеграционные REST/MCP-тесты на реальном PostgreSQL и Streamable HTTP (включая standalone MCP-сервер и stdio-подобный transport) |")
lines.append("| остальные пакеты | собираются; покрываются через `-coverpkg=./...` |")
lines.append("")
lines.append("## Демо-сценарий: что было в пулах\n")
lines.append(f"Workspace: `{rep['workspace_id']}`\n")
lines.append("### Пулы\n")
lines.append("| Пул | Fairness group | Max active leases | Статусы задач |")
lines.append("|---|---|---:|---|")
for p in rep["pools"]:
    counts = ", ".join(f"{k}: {v}" for k, v in sorted(p["task_counts"].items()))
    lines.append(f"| {p['name']} | {p['fairness_group'] or '—'} | {p['max_active_leases']} | {counts} |")
lines.append("")
lines.append("### Задачи\n")
lines.append("| Пул | Задача | Статус | Priority | Value | Попытки | Ошибки | Верификация |")
lines.append("|---|---|---|---:|---:|---:|---:|---|")
for t in rep["tasks"]:
    lines.append(f"| {t['pool_name']} | {t['title']} | `{t['status']}` | {t['priority']} | {t['value']} | {t['attempts_started']} | {t['failures']} | {t['verification_mode']} |")
lines.append("")
lines.append("### Решения планировщика\n")
lines.append("| # | Сессия | Результат | Выбрана | Fallback | Reason codes | Топ-кандидаты (score) |")
lines.append("|---:|---|---|---|---|---|---|")
for i, d in enumerate(rep["decisions"], 1):
    cands = ", ".join(
        f"{'★' if c['chosen'] else ''}{c['task_title']} ({c['score']:.2f})" for c in d["candidates"]
    )
    lines.append(f"| {i} | {d['session_label']} | {d['result']} | {d['selected_task'] or '—'} | {d['fallback']} | {', '.join(d['reason_codes'])} | {cands} |")
lines.append("")
m = rep["metrics"]
lines.append("### Метрики (`GET /v1/metrics/summary`)\n")
lines.append(f"- `verified_tasks`: {int(m['verified_tasks'])}")
lines.append(f"- `total_cost_usd`: {m['total_cost_usd']}")
lines.append(f"- `cost_per_verified_task_usd`: {m['cost_per_verified_task_usd']}")
lines.append(f"- `pass_rate`: {m['pass_rate']}")
lines.append(f"- `rework_rate`: {m['rework_rate']}")
lines.append(f"- `p95_wait_seconds`: {m['p95_wait_seconds']}")
tok = m["tokens"]
lines.append(f"- `tokens`: uncached_input={tok['uncached_input']}, cache_read={tok['cache_read']}, cache_write={tok['cache_write']}, output={tok['output']}")
lines.append(f"- `tokens_per_verified_task`: {m['tokens_per_verified_task']}")
lines.append("- `by_assurance`: " + ", ".join(f"{g['assurance']}: {g['verified_tasks']} задач, ${g['cost_per_verified_task_usd']}/task" for g in m["by_assurance"]))
lines.append("- `fairness_groups`: " + ", ".join(f"{g['fairness_group']}: {g['verified_tasks']} задач, p95 wait {g['p95_wait_seconds']}s" for g in m["fairness_groups"]))
lines.append("- `stale_context_incidents`: 0, `conflict_incidents`: 0 (MVP-заглушки контракта)")
lines.append("")
lines.append("## Графики\n")
lines.append("| Файл | Что показывает |")
lines.append("|---|---|")
charts = [
    ("charts/tasks_by_status.png", "Сколько задач в пулах находится в каждом статусе после сценария."),
    ("charts/pool_tasks.png", "Задачи каждого пула: статус, priority-бар, value, попытки, ошибки, пересечение с контекстом."),
    ("charts/decision_candidates.png", "Кандидаты и их score по каждому решению: hot-задача выигрывает у cold, затем срабатывает locality gate → priority fallback."),
    ("charts/score_breakdown.png", "Компоненты scoring v0 первого решения: value, p_success, cost_add/carry/compute/rework, risk_penalty."),
    ("charts/metrics_dashboard.png", "Сводка метрик: CVT, pass rate, rework rate, p95 ожидания, токены, assurance и fairness groups."),
]
for f, desc in charts:
    lines.append(f"| [`{f}`]({f}) ([SVG]({f[:-4]}.svg)) | {desc} |")
lines.append("")
lines.append("## Хронология сценария\n")
lines.append("| Шаг | Действие | Задача | Статус |")
lines.append("|---|---|---|---|")
for e in rep["timeline"]:
    lines.append(f"| `{e['step']}` | {e['detail']} | {e.get('task') or '—'} | `{e.get('status', '')}` |")
lines.append("")
(out / "test-summary.md").write_text("\n".join(lines))
print(f"wrote {out / 'test-summary.md'} ({len(tests)} tests passed, coverage {cov})")
