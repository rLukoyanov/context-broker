# OpenCode → Context Broker telemetry plugin

Плагин для OpenCode 1.x, который автоматически отправляет телеметрию в V1 hooks-адаптер Context Broker:

- `tool.execute.after` для `read` / `edit` / `write` / `apply_patch` → события `PostToolUse` (`artifacts_seen` / `artifact_written`), чтобы манифест контекста сессии в брокере обновлялся по мере работы агента;
- `message.updated` для завершённых assistant-сообщений → события `usage` с реальными токенами (input, cache read/write, output + reasoning) и моделью/провайдером;
- `session.compacted` → событие `compaction` (манифест становится `unknown/cold`);
- на `session.idle` очередь принудительно сбрасывается (flush), чтобы последние события не потерялись при завершении `opencode run`.

Плагин не ломает работу агента: сетевые ошибки/недоступность брокера только пишутся в лог, а очередь батчится (по умолчанию раз в 500 мс).

## Требования

- Context Broker с включённым hooks-адаптером `POST /v1/adapters/hooks/{sessionId}` (реализован в `go/internal/service/hooks.go`).
- Созданная сессия брокера (`sess_...`) и её токен:
  - `cb_sess_...` — session-токен (проще всего, тот же, что для MCP; брокер примет события как `self_report` с confidence 0.4);
  - `cb_ingest_...` — ingest-токен (`CB_INGEST_TOKEN` на стороне брокера), если нужен доверенный источник `hooks` с confidence 0.6.
- В брокере зарегистрированы артефакты с `ref`, совпадающими с файлами репозитория (например, `repo://shop/src/app.go`), иначе события чтения/записи будут `unmatched`.

## Установка

Плагин — обычный ESM-модуль без внешних зависимостей. Достаточно указать путь к `src/index.js` в массиве `plugin` конфига OpenCode (для OpenCode 1.18.x это ключ `plugin`, не `plugins` — `plugins` используется Desktop GUI-плагинами):

```jsonc
{
  "plugin": [
    [
      "file:///absolute/path/to/context-broker/integrations/opencode-context-broker/src/index.js",
      {
        "brokerUrl": "http://127.0.0.1:8787",
        "sessionId": "sess_...",
        "token": "cb_sess_...",
        "repoRef": "repo://shop/",
        "repoRoot": "/absolute/path/to/repo"
      }
    ]
  ]
}
```

Путь к плагину можно указать и обычной строкой (`/absolute/path/.../src/index.js`); `file://`-URL удобнее, если в пути есть пробелы.

После правки `~/.config/opencode/opencode.jsonc` перезапусти OpenCode (или `opencode service restart` для Desktop). Проверка:

```bash
opencode debug config | head -n 5
# в выводе должно появиться:
# [context-broker] telemetry: url=http://127.0.0.1:8787 session=sess_... ...
```

### Переменные окружения (альтернатива опциям)

Если не хочется хранить секрет в `opencode.jsonc`, не задавай `sessionId`/`token` в options и выставь окружение процесса OpenCode:

| Переменная | Опция | По умолчанию |
|---|---|---|
| `CB_URL` | `brokerUrl` | `http://127.0.0.1:8787` |
| `CB_SESSION_ID` | `sessionId` | — (обязательно) |
| `CB_SESSION_TOKEN` / `CB_INGEST_TOKEN` | `token` (`sessionToken` / `ingestToken`) | — (обязательно; ingest имеет приоритет) |
| `CB_REPO_REF` | `repoRef` | — |
| `CB_REPO_ROOT` | `repoRoot` | `worktree` / `directory` из OpenCode |
| `CB_OPENCODE_SESSION_ID` | `opencodeSessionId` | все сессии OpenCode |
| `CB_HOOK_SOURCE` | `source` | `hooks` |
| `CB_PLUGIN_DEBUG=1` | `debug: true` | выключено |

Дополнительные опции: `batchMs` (50..60000, по умолчанию 500), `maxBatch` (1..200, по умолчанию 100), `enabled: false`.

## Как это работает

1. OpenCode вызывает хук `tool.execute.after` после чтения/редактирования файла. Плагин маппит `filePath` (или заголовки `*** Update File:` из `apply_patch`) в путь и отправляет `PostToolUse`:
   - `read` → `{"action":"seen","cache_state":"hot"}` → брокер обновляет манифест (`in_context`) и учитывает токены артефакта;
   - `edit`/`write`/`apply_patch` → `{"action":"written"}` → брокер помечает запись `unknown/cold`.
2. На `message.updated` с `time.completed` плагин считает дельту токенов относительно уже отправленного по этому `messageID` и шлёт событие `usage`. `output_tokens = tokens.output + tokens.reasoning` — так же, как OpenCode считает стоимость. Если сообщение завершилось без `time.completed`, дельта отправится на `session.idle`.
3. `session.compacted` отправляет `compaction` — весь манифест становится `unknown/cold` (retained ids не передаются).
4. `repoRoot` + `repoRef` переводят абсолютный путь файла в ref артефакта (как в hooks-адаптере). Файлы вне `repoRoot` игнорируются брокером.

## Ограничения

- Один экземпляр плагина шлёт телеметрию в одну сессию брокера. Если в одном процессе OpenCode несколько параллельных сессий должны писать в разные сессии брокера, задай фильтр `opencodeSessionId` (например, `ses_...` из OpenCode) или запускай отдельные инстансы/конфиги.
- `usage` приходит без `lease_id` (плагин не знает активный lease MCP-инструмента); брокер записывает usage на сессию, а не на конкретную задачу.
- Плагин не перехватывает `bash`/MCP-инструменты и не читает содержимое файлов — только пути и usage из событий OpenCode.
- Проверено на OpenCode 1.18.30 (`@opencode-ai/plugin` 1.14.29, legacy-hooks API `export default async (input, options) => Hooks`).
- Сессионный токен понижается брокером до `self_report` (confidence 0.4): для доверенной телеметрии используй `CB_INGEST_TOKEN`.

## Тесты

```bash
cd integrations/opencode-context-broker
node --test test/*.test.mjs
```

Тесты покрывают маппинг инструментов, `apply_patch`, дельты usage, `session.idle`/`session.compacted`, батчинг, ошибки HTTP, фильтр по OpenCode-сессии и загрузку плагина без OpenCode-зависимостей.
