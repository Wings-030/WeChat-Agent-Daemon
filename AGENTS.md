# Developing wxagd

## Architecture and data flow

wxagd is a modular monolith. One pure Go daemon runs the message pipeline, scheduler, local MCP server and embedded web console. It opens separate SQLite databases for operational state and long-term memory. Agent WeChat and Antigravity CLI (`agy`) run outside the daemon. Start at [main.go](cmd/wxagd/main.go) to see how the components are wired.

- **Incoming chat.** The channel adapter normalizes an event into `channel.InboundEvent`. The inbox commits receipts before dispatch. The pipeline queues work per chat, checks access, handles local commands and batches messages that qualify for a reply. It selects authorized history and memory and binds tools for this sender before calling `RunTurn`. Reserve the batch with `BeginDispatch` before tools can send. Only pending receipts are replayable.
- **Model and delivery.** The runtime assembles the turn using prompt helpers and talks to `agy` over ACP. The CLI can call local MCP tools before returning text. Follow both tool sends and final replies through delivery and the channel adapter. Record sends in the actual recipient's history, including sends to another chat.
- **Scheduled work.** The scheduler computes due times. The store persists and claims tasks. The pipeline rechecks current permissions and dispatches through the proactive path.
- **Console.** Browser controls call authenticated Go handlers. Follow a setting from its form through the HTTP API to configuration validation, save/reload and the consuming component. A value that saves successfully still needs a behavioral test.

## Before adding code

1. Check the request, `git status` and recent commits. Preserve unrelated edits. Read the relevant workflow in [README.md](README.md) and find the responsible package below.
2. Search for the existing behavior, including callers, sibling implementations, tests and configuration keys. For example, `git grep -n -E 'GroupTarget|groupReply|group_reply'` reveals the separate layers of a group reply.
3. Extend the existing function, type, handler or test that owns the behavior. Reuse validation, storage queries, transport clients and UI controls. When two paths need the same rule, put it in the package that owns the rule and call it from both.
4. **Create a file only for a distinct responsibility.** Before adding a `.go` file, identify the nearest existing file and explain why the new responsibility belongs separately. Name it for the behavior. Avoid one file per ticket, parallel implementations, catch-all helpers and wrappers that only rename an existing call. Check for import cycles before moving shared code.
5. Keep each layer responsible for its own decisions. For example, changing group reply formatting belongs in the existing reply path. It should leave wake rules, tool permissions and delivery accounting intact. Fix a shared defect at its source.
6. When adding, moving, renaming or removing files or changing ownership, update this map in the same change. Keep matching test files covered by the naming convention below.

## Repository map

### Root and supporting directories

| Location | Responsibility |
| --- | --- |
| `AGENTS.md`, `README.md`, `README.zh-CN.md`, `LICENSE` | Development guide, paired user guides and AGPL-3.0 license. Keep both READMEs synchronized for workflow changes. |
| `.github/workflows/` | `ci.yml` runs formatting, `go vet`, `go test`, shell syntax checks and Linux builds. `release.yml` verifies, builds Linux `amd64`/`arm64` archives with checksums and publishes GitHub Releases on `v*` tags. |
| `go.mod`, `go.sum`, `.gitignore` | Go module requirements, dependency checksums and local artifact exclusions. Reuse existing dependencies first. |
| `cmd/` | Executable entry points. The daemon and its isolated preview share `cmd/wxagd/`. |
| `internal/` | Private Go packages organized by responsibility. Use the package map below to find the implementation. |
| `configs/` | [config.example.yaml](configs/config.example.yaml) documents settings and example values. Keep live configuration and credentials out of Git. |
| `docs/` | [contracts.md](docs/contracts.md) covers protocols. [memory-architecture.md](docs/memory-architecture.md) defines identity and visibility. [deployment.md](docs/deployment.md) and [deployment.zh-CN.md](docs/deployment.zh-CN.md) cover manual installation, backup and rollback. `previews/` stores console screenshots embedded in the READMEs. |
| `install.sh`, `update.sh`, `uninstall.sh` | User entry points for managed installations. Shared lifecycle logic lives in `scripts/deploy.sh`. |
| `scripts/` | `build-linux.ps1` builds Linux binaries. `deploy.sh` manages releases. `restore.sh` stops the service and invokes offline restore. `test-webui.py` runs browser regression against its own preview. |
| `scripts/` service files | `wxagd.service` is the user unit. `operations.conf` and `journald@wxagd.conf` configure system service operations and journal retention. Check the installation type before changing paths. |
| `dist/` | Ignored local build outputs. Rebuild from source and keep binaries out of commits. |
| `web/` | Embedded browser assets. See the console section for the client and server split. |

### Go source map

Each heading names a directory. File names are relative to that directory. Look for a sibling `<name>_test.go` first, then search package tests by symbol. Additional suites are listed where the names differ.

#### `cmd/wxagd/` — process lifecycle and preview

- `main.go` parses flags, opens stores, constructs services, wires reloads and coordinates shutdown. `incidents.go` routes selected log events into incident storage.
- `preview.go` runs the isolated environment with fake services. `preview_native.go` simulates Native management, `preview_scenes.go` seeds chats and scenarios, and `preview_stickers.go` seeds stickers. Keep fixtures isolated from real adapters and data.

#### `internal/channel/` — shared transport contracts

- `channel.go` defines events, capabilities and adapter interfaces. `registry.go` manages active adapters, status, pause checks and outbound routing. `inbox.go` handles durable receipt and replay of pending events.

#### `internal/channel/native/` — Agent WeChat integration

- `adapter.go` owns connection lifecycle, provider requests and send confirmation. `media.go` handles deferred attachments, media transfers and upload cleanup. `events.go` owns catch-up, SSE, event conversion, cursor recovery and acknowledgements. `login.go` manages account discovery, selection, QR login and account operation polling.
- `management.go` validates and executes management operations and polls results. `read.go` handles directory lookups, shared message decoding and chat and message queries. `forward.go` prepares forwarded messages.
- `reply.go` validates group membership and source messages and resolves quote or mention fields. `tools.go` implements Native actions, sticker preparation and album sends.
- `saved.go` syncs and downloads saved stickers. `frequency.go` observes sticker usage and refreshes the collection. `sticker_source.go` verifies the selected source before sending.

#### `internal/channel/weixinoc/` — Weixin OC integration

- `adapter.go` handles QR login, session context and sends. `poll.go` owns update polling, event conversion, sync checkpoints and session timeout recovery. `media.go` owns CDN uploads, downloads and deferred media resolution. `crypto.go` contains protocol-specific media encryption and padding. Keep provider details inside this adapter.

#### `internal/pipeline/` — conversation orchestration

| Files | Responsibility |
| --- | --- |
| `engine.go`, `access.go`, `acl.go` | Engine lifecycle and batch execution, channel bindings, proactive target checks and revocation, admission and rate checks respectively. |
| `inbound.go` | Handle inbound events, local command routing, admission checkpoints and receipt transitions. |
| `proactive.go` | Manual and scheduled turns, draft generation and one-use confirmation tickets. |
| `debounce.go`, `queue.go`, `limits.go` | Batch related events and handle recalls, serialize work per chat and bound concurrent turns across chats. |
| `commands.go`, `admin.go` | Parse and execute local commands, deliver control replies or bind administrator actions to the current turn. |
| `person.go`, `privacy.go` | Resolve identities and audiences, then enforce resets for forgotten or recalled content. |
| `context.go`, `group_context.go`, `preview.go` | Assemble batch media, administrator profiles, history, memory and system input, render group timelines and recovery context, and preview assembled prompts. |
| `delivery.go`, `reply.go`, `humanize.go` | Coordinate tool sends, receipts and queued stickers, resolve group overrides and apply targeting to the first text, and clean or split model output into bubbles. |
| `analysis.go`, `reaction.go`, `learning.go` | Run sticker analysis jobs, choose eligible reactions and process conversation samples into facts. |
| `scheduler.go` | Check task eligibility, dispatch due work and record outcomes. |
| `pipeline_test.go`, `group_test.go`, `profile_test.go` | Shared engine fixtures and integration cases, group behavior and administrator profile isolation. |

#### `internal/runtime/` — model execution contracts

- `runtime.go` defines session, turn and adapter types. `monitor.go` describes model, usage and quota reporting. `policy.go` evaluates host tools and records decisions.
- `permissions.go` defines the per-input `TurnPermissions` value shared by batches, runtime sessions, MCP and host policy. It checks sender identity, Native administrator eligibility and task owner access. Keep live revocation checks at the point of use.
- `prompt.go` selects history rows and delegates turn formatting to `internal/prompt/`. `reparse_windows.go` and `reparse_other.go` provide platform-specific path checks.
- `internal/runtime/claude/` and `internal/runtime/codex/` contain only placeholders. Neither implements an active runtime.

#### `internal/runtime/agy/` — Antigravity CLI adapter

- `acp_client.go` handles subprocess communication and ACP requests. `adapter.go` manages processes, sessions, turns, cancellation and recovery. `cursor.go` tracks context already sent to a live session.
- `usage.go` reads bounded per-turn agy transcript windows and reconciles response steps with ACP totals before cleanup.
- `monitor.go` discovers models and usage. `quota.go` checks and refreshes quota. `quota_schedule.go` schedules checks, persists the cache and handles release. `incidents.go` classifies runtime and tool failures.
- `draft.go`, `learning.go` and `sticker.go` run draft generation, fact selection and sticker description respectively. Discover models and reasoning levels from the CLI.

#### `internal/mcp/` — model tools

- `server.go` handles the local protocol, session bindings, tool exposure, target authorization (`resolveTargetChatID`) and dispatch. Use `defineTool` to attach catalog descriptions to the schema. Keep names, types, required fields, capability checks and execution in MCP. Never infer permission from the catalog. `gateway.go` defines capability and request/result contracts. `image_bridge.go` validates outbound media paths and cleans temporary files.
- `admin.go` handles privileged tools, `memory.go` binds memory tools to the current audience, `history.go` scopes history, message and chat reads, and `schedule.go` manages task tools using the shared runtime rules.
- `native.go` routes Native tools. `native_send.go` builds Native send requests. `send.go` defines text, voice, image and file schemas and records delivery for the actual recipient through hooks. `reaction.go` handles sticker selection and queue requests. `voice.go` handles speech sends. Keep provider wire details in the adapter.

#### `internal/prompt/` and `internal/prompt/templates/` — model wording

- `builder.go` embeds templates, composes system instructions and exposes defaults. Use `prompt.Text` and `prompt.Join` for instructions and event templates. Keep temporary guidance in `TurnNotes`. The default persona comes from the template when the config key is absent. Preserve explicit overrides, including empty strings.
- Template names omit the `.tmpl` suffix here. `core` and `persona` set defaults. `admin`, `public`, `group_admin` and `group_public` cover roles. `group` defines shared timeline and audience rules. `group_probability` guides randomly selected group turns. `history`, `memory` and `learning` cover context and fact extraction. `draft`, `proactive` and `scheduled` cover task modes. `media`, `listen`, `voice`, `sticker_request` and `sticker` (analysis), `stickers` (sending), `pat`, `pat_event` and `pat_context` cover attachments and interactions.
- `context.go` formats turn sections, history, learning samples, chat lines, quotes and attachments. Callers select authorized data. `tools.go` owns MCP descriptions, parameter wording and model-facing failure guidance. Use `tools_test.go` and the binding tests in `internal/mcp/server_test.go` to check catalog coverage.
- Write all built-in model instructions and descriptions in English in this package. Keep it independent of application packages. Preserve literal confirmation commands, original messages and user settings. Chinese console labels and the three editable quick-message presets stay in the frontend.

#### `internal/usage/` — runtime-independent accounting

- `usage.go` owns nullable token counters, turns, steps, collection checkpoints, the bounded asynchronous recorder and storage contracts. Keep provider parsing in its runtime adapter.

#### `internal/sticker/` — saved reaction vocabulary and matching

- `item.go` defines sticker metadata, fixed categories and manual field ownership. `search.go` ranks candidate items and chooses matches. Storage and model execution stay outside this package.

#### `internal/store/` — operational SQLite database

- `usage.go` stores usage turns, steps and collection cursors transactionally, queries statistics and rolls expired turns into daily aggregates.

- `store.go` opens and closes the database. `migrations.go` owns schema upgrades. `repositories.go` handles cursors, tokens, deduplication, sessions, chat logs and audits.
- `inbox.go` persists receipts and transitions through admission and dispatch. `progress.go` tracks missed messages, reply positions, recalls and replay. `native_operations.go` reserves operations and records outcomes.
- `schedule.go` persists tasks and runs. `learning.go` queues conversation samples. `voice.go` reserves synthesis budget and cooldown. `incidents.go` classifies, redacts, filters and prunes failures.
- `stickers.go` tracks saved items, annotations and policy. `frequency.go` records usage and collection decisions. `analysis.go` manages analysis jobs, descriptions and vectors. `migration_test.go` covers database upgrades.

#### `internal/memory/` — long-term memory database

- `store.go` owns the memory schema, persistence, profiles and shared version filtering. `search.go` owns scoped FTS and vector retrieval, ranking and calls to `exposure.go` for read registration. `identity.go` projects verified owner pairs and their aliases without migrating facts. Keep private recall and grouped display tied to the current verified pair. `scope.go` defines access scopes. `audience.go` checks audience, evidence and fact writes.
- `conflict.go` flags conflicts and blocked sources. `archive.go` archives duplicates. `exposure.go` tracks reads and pending session resets.
- `embedding.go` handles embedding requests and vector math. `tokenizer.go` builds search tokens and FTS queries. `graph.go` constructs the memory graph. `center.go` supports inspection, export and visibility changes.
- `memory_test.go` covers core behavior, `fact_test.go` evidence and privacy, `version_test.go` corrections and forgetting, `migrate_test.go` schema changes and `acceptance_test.go` forgetting after reindexing.

#### `internal/config/` — settings

- `config.go` defines settings, defaults, parsing, validation and secret discovery. `manager.go` saves, watches and reloads configuration. `commands.go` defines built-in commands. `mail.go` validates delivery settings. `native.go` resolves Native credentials.
- Preserve existing configuration compatibility. Check the example YAML, API serialization, UI save/reload and runtime consumer together.

#### Scheduling, media and operations

| Directory | Files and responsibilities |
| --- | --- |
| `internal/scheduler/` | `task.go` defines targets, tasks and next-run calculation. Storage and dispatch belong to `store` and `pipeline`. |
| `internal/media/` | `sandbox.go` isolates and prunes chat files. `tts.go` prepares speech text and calls synthesis. `media_test.go` covers sandbox isolation and cleanup. |
| `internal/backup/` | `snapshot.go` creates, verifies and lists snapshots and checks when one is due. `restore.go` restores a verified snapshot offline. |
| `internal/logging/` | `logger.go` configures structured logging, levels, secret registration and redaction. |
| `internal/ops/` | `alerts.go` watches operational conditions and sends alerts. `mail.go` delivers test and notification mail. `mail_watch.go` watches Native health for mail notifications. |

#### `internal/webui/` — console HTTP API

- `server.go` owns routes, overview, proactive actions and model controls. `settings.go` owns configuration forms, protected fields and secret preservation. `weixinoc_login.go` handles OC QR binding and toggles. `account.go` handles console credentials, authentication and session checks. `identity.go` manages owner identity pairing.
- `native.go` handles Native management requests. `native_login.go` handles account selection, connection controls and QR login and polling. `stickers.go` handles sticker settings and analysis requests.
- `usage.go` validates usage queries and serves authenticated metrics, drill-downs and CSV exports.
- `activity.go` serves activity. `memory.go` handles memory inspection, graph, edits and exports. `backups.go` exposes snapshots. `tasks.go` handles task operations and administrative logging. `incidents_test.go` checks incident reporting.

#### `web/` — embedded console

- When adding a panel script, update both the asset list in `embed.go` and the deferred script order in `index.html`. Load panel factories before `app.js`. `index.html` owns markup and controls, `style.css` shared layout and appearance, `glass.css` and `lake.webp` the twilight theme, and `wxagd.svg` the application icon.
- `i18n.js` selects the console language and translates UI strings. `app.js` manages shared UI state, API requests and settings. `native.js` handles Native management and account-bound requests. `stickers.js` owns the saved sticker browser, search preview, analysis and policy controls. `usage.js` manages usage filters, charts, rankings and turn details. `tasks.js` manages task editing, scheduling previews and timers. `memory.js` owns the memory views, requests and editor. `stargraph.js` renders the interactive memory graph. Reuse existing controls and preserve graph interactions. Keep native HTML, CSS and JavaScript with matching Simplified Chinese and English labels.

## Invariants to test

- Recheck sender identity, administrator status and tool scope in Go on every turn. A shared group session must never pass privileges between speakers. Keep financial, destructive-action and credential restrictions intact. Redact tool and denial logs.
- Isolate sessions, media and tasks by channel, account and chat. Verify memory visibility for the whole receiving audience. Never expose private memories to a group.
- **Known account-switch limitation.** agy `chatKey`, the `chat_sessions` primary key and `Sandbox.ChatDir` use channel and chat ID only. A fake ACP test reproduced session reuse across accounts both live and after adapter restart. Keep this in mind when testing account changes. Session migration is deferred.
- Keep wake conditions independent of group reply mode. A per-group override wins over the global setting. Apply targeting only to the first text. Plain replies still require membership, sender and recall checks.
- Never retry sends with unknown outcomes. Check failures and cancellations as well as successful delivery. Never test against real chats without explicit approval.

## Commit messages

- Use Conventional Commits for every commit. Write the subject as `type(scope): summary` or `type: summary` when the change spans several areas.
- Use a lowercase type such as `feat`, `fix`, `refactor`, `test` or `docs`. Choose a short lowercase scope for the affected component. Start the English summary with a lowercase imperative verb and omit the final period.
- Check recent subjects with `git log -10 --oneline` before committing. For example, `feat(prompt): check recent chat history when context is missing` follows this convention.

## Verification and delivery

- Format Go edits with `gofmt` and extend focused tests. For broad changes run `go test ./...`, `go vet ./...` and `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...` unless the user narrows the scope.
- Use `go run ./cmd/wxagd -preview` for isolated manual checks and `python3 scripts/test-webui.py` with Playwright and Chromium for browser regression. For deployment script changes, check shell syntax and exercise failure paths in isolation.
- Verify documentation links and compare this map with `git ls-files`. Run `git diff --check` and review the staged diff for unrelated edits, secrets, local data and builds. Follow the requested Git identity, branch, push and deployment scope. Report checks and remaining gaps.
