# OpenCode → Context Broker telemetry plugin (V1 + V2)

Плагин для OpenCode 1.x (V1) и OpenCode 2.x (V2), который автоматически отправляет телеметрию в V1 hooks-адаптер Context Broker:

- чтение/редактирование файлов инструментами `read` / `edit` / `write` / `apply_patch` → события `PostToolUse` (`artifacts_seen` / `artifact_written`), чтобы манифест контекста сессии в брокере обновлялся по мере работы агента;
- usage завершённых assistant-сообщений/шагов (input, cache read/write, output + reasoning) → события `usage`;
- компакция контекста → событие `compaction` (манифест становится `unknown/cold`);
- при `session.idle` очередь принудительно сбрасывается (flush), чтобы последние события не потерялись при завершении `opencode run`.

Один и тот же ESM-модуль поддерживает оба API: V2 вызывает `id` + `setup(ctx)`, V1 (1.18.29+) вызывает `server(input, options)`. Runtime-зависимостей от `@opencode/plugin` или `@opencode-ai/plugin` нет.

Плагин не ломает работу агента: сетевые ошибки/недоступность брокера только пишутся в лог, а очередь батчится (по умолчанию раз в 500 мс).

## Требования

- Context Broker с включённым hooks-адаптером `POST /v1/adapters/hooks/{sessionId}` (реализован в `go/internal/service/hooks.go`).
- Созданная сессия брокера (`sess_...`) и её токен:
  - `cb_sess_...` — session-токен (проще всего, тот же, что для MCP; брокер примет события как `self_report` с confidence 0.4);
  - `cb_ingest_...` — ingest-токен (`CB_INGEST_TOKEN` на стороне брокера), если нужен доверенный источник `hooks` с confidence 0.6.
- В брокере зарегистрированы артефакты с `ref`, совпадающими с файлами репозитория (например, `repo://shop/src/app.go`), иначе события чтения/записи будут `unmatched`.
- OpenCode 1.18.29+ (V1) или OpenCode 2.x (V2). Проверено на 1.18.30 и 2.7.0.

## Установка

### OpenCode V2 (2.x)

V2 загружает локальный плагин как **директорию** с `package.json` и `exports` (файл-путь в V2 не поддерживается). Добавь в `~/.config/opencode/opencode.jsonc`:

```jsonc
{
  "plugins": [
    {
      "package": "/absolute/path/to/context-broker/integrations/opencode-context-broker",
      "options": {
        "brokerUrl": "http://127.0.0.1:8787",
        "sessionId": "sess_...",
        "token": "cb_sess_...",
        "repoRef": "repo://shop/",
        "repoRoot": "/absolute/path/to/repo"
      }
    }
  ]
}
```

`package.json` плагина экспортирует `"." -> "./src/index.js"`; V2 читает у default-экспорта `id: "context-broker-telemetry"` и `setup(ctx)`, регистрирует `ctx.tool.hook("execute.after", ...)` и подписку `ctx.event.subscribe()`, а cleanup отписывается и досылает очередь.

### OpenCode V1 (1.18.29+)

V1 указывает путь к файлу в массиве `plugin` (не `plugins` — `plugins` используется V2/Desktop GUI-плагинами):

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

Путь можно указать и обычной строкой (`/absolute/path/.../src/index.js`); `file://`-URL удобнее, если в пути есть пробелы.

После правки `~/.config/opencode/opencode.jsonc` перезапусти OpenCode (или `opencode service restart` для Desktop). Проверка V1:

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
| `CB_REPO_ROOT` | `repoRoot` | `worktree` / `directory` / `location.directory` из OpenCode |
| `CB_OPENCODE_SESSION_ID` | `opencodeSessionId` | все сессии OpenCode |
| `CB_HOOK_SOURCE` | `source` | `hooks` |
| `CB_PLUGIN_DEBUG=1` | `debug: true` | выключено |

Дополнительные опции: `batchMs` (50..60000, по умолчанию 500), `maxBatch` (1..200, по умолчанию 100), `enabled: false`.

## Как это работает

| Что происходит | OpenCode V1 | OpenCode V2 |
|---|---|---|
| чтение/редактирование файла | `tool.execute.after` → `filePath` (или заголовки `*** Update File:` у `apply_patch`) | `ctx.tool.hook("execute.after")` → `event.input` (ошибочные вызовы `status: "error"` пропускаются) |
| usage | `message.updated` с `time.completed`: дельта токенов по `messageID` | `session.step.ended`: токены шага по `assistantMessageID` |
| компакция | `session.compacted` | `session.compaction.ended` |
| завершение хода / flush | `session.idle` | `session.idle` |

1. Инструменты чтения/записи маппятся в `PostToolUse`:
   - `read` → `{"action":"seen","cache_state":"hot"}` → брокер обновляет манифест (`in_context`) и учитывает токены артефакта;
   - `edit`/`write`/`apply_patch` → `{"action":"written"}` → брокер помечает запись `unknown/cold`.
2. Usage-события отправляются дельтами: `output_tokens = tokens.output + tokens.reasoning` — так же, как OpenCode считает стоимость; повторные события по тому же сообщению/шагу не приводят к двойному счёту. Если V1-сообщение завершилось без `time.completed`, дельта отправится на `session.idle`.
3. Компакция отправляет `compaction` — весь манифест становится `unknown/cold` (retained ids не передаются).
4. `repoRoot` + `repoRef` переводят абсолютный путь файла в ref артефакта (как в hooks-адаптере). Файлы вне `repoRoot` игнорируются брокером.

## Ограничения

- Один экземпляр плагина шлёт телеметрию в одну сессию брокера. Если в одном процессе OpenCode несколько параллельных сессий должны писать в разные сессии брокера, задай фильтр `opencodeSessionId` (например, `ses_...` из OpenCode) или запускай отдельные инстансы/конфиги.
- V2 `session.step.ended` не содержит `providerID`/`modelID`, поэтому usage уходит без них — брокер подставляет `agent.provider`/`agent.model` из сессии, заданные при её создании. В V1 провайдер и модель берутся из `message.updated`.
- `usage` приходит без `lease_id` (плагин не знает активный lease MCP-инструмента); брокер записывает usage на сессию, а не на конкретную задачу.
- Плагин не перехватывает `bash`/MCP-инструменты и не читает содержимое файлов — только пути и usage из событий OpenCode.
- V1: проверено на OpenCode 1.18.30 (объектная форма `server()` поддерживается с 1.18.29; более старым V1 нужен отдельный function-entrypoint). V2: проверено на OpenCode 2.7.0 (`@opencode/cli` 2.7.0).
- Сессионный токен понижается брокером до `self_report` (confidence 0.4): для доверенной телеметрии используй `CB_INGEST_TOKEN`.

## Тесты

```bash
cd integrations/opencode-context-broker
node --test test/*.test.mjs
```

Тесты покрывают маппинг инструментов, `apply_patch`, V1 usage-дельты, V2 `session.step.ended`, idle/compacted/compaction.ended, батчинг, ошибки HTTP, фильтр по OpenCode-сессии, V2 `setup()` с mock-контекстом (`ctx.tool.hook`, `ctx.event.subscribe`, cleanup/abort) и V1 `server()`.
