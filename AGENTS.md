# AGENTS.md

Guidance for coding agents working on **WeChat-Agent-Daemon** (`wxagd`).

## 1. Project Overview

**WeChat-Agent-Daemon** is a lightweight, self-hosted, single-admin personal WeChat Agent daemon written in **Go**.

- **Channels**: Unified `Channel` abstraction supporting both `agent-wechat-native` (v4.x local HTTP/SSE daemon) and `weixin_oc` (`ilinkai.weixin.qq.com` long-polling), exposing all protocol-supported capabilities per channel.
- **Agent Runtime**: Uses official Agent CLIs (`agy` first; `codex` and `claude` next) as the reasoning and tool-calling engine rather than calling LLM chat APIs directly. Platform capabilities are exposed to CLIs via a local **MCP server**.
- **Core Built-in Subsystems**: Minimal SQLite long-term memory (Profile + scoped atomic memories + FTS5 + in-memory vector search), inbound STT pipeline, outbound TTS tool, lightweight local meme library, persistent SQLite cron/one-shot scheduler, human-like chat output pipeline, dry-run rollout mode, and an embedded Chinese admin WebUI.
- **Authoritative Specification**: Always read [docs/requirements.md](docs/requirements.md) (v1.0) before designing or implementing features. Do not silently contradict locked decisions in Section 9 without explicit user approval.

## 2. Repository Structure

```text
cmd/
  wxagd/                  # Main daemon entrypoint
  memory-import/         # Offline memory cleaning & import CLI
configs/                  # Example configuration templates (*.example.*)
docs/
  requirements.md         # Authoritative v1.0 requirements specification
internal/
  channel/
    native/               # agent-wechat-native v4 adapter
    weixinoc/             # weixin_oc (ilinkai) adapter
  config/                 # Config loading, validation, hot-reload
  mcp/                    # Local MCP server exposing WeChat, memory, voice, meme, schedule tools
  media/                  # STT / TTS peripheral clients & lightweight local meme store
  memory/                 # Scoped SQLite memory (Profile, FTS5, in-memory cosine search, audit)
  pipeline/               # Access control, wake/probability, debounce, STT, output humanization, dry-run mode
  runtime/
    agy/                  # Antigravity CLI adapter (isolated app-data-dir)
    codex/                # Codex CLI adapter
    claude/               # Claude CLI adapter
  scheduler/              # Daemon-owned persistent SQLite scheduler
  store/                  # Core SQLite storage (cursors, dedupe, sessions, chat log, audit)
  webui/                  # Admin auth, REST API, embedded WebUI serving
scripts/                  # Cross-compilation and deployment helpers
web/                      # WebUI frontend assets (embedded via //go:embed)
```

## 3. Non-Negotiable Architecture & Engineering Constraints

### 3.1 Go Toolchain & Pure Static Cross-Compilation
- **Language**: Go only. Target production host is a constrained Linux x86_64 VPS (`2 vCPU / 3.8 GiB RAM / ~4.4 GB free disk`).
- **Zero CGO**: Always keep `CGO_ENABLED=0` compatibility so Windows hosts can cross-compile a single self-contained Linux binary in seconds:
  ```powershell
  $env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
  go build -trimpath -ldflags="-s -w" -o dist/wxagd ./cmd/wxagd
  ```
- **SQLite**: Use pure-Go SQLite (`modernc.org/sqlite`) with FTS5. Never add CGO dependencies, external vector databases, or local ONNX/Python runtimes.
- **Memory Budget**: Keep the idle Go daemon process well under 150 MiB RSS (excluding child CLI processes).

### 3.2 Original Implementation
- Write all code from scratch. Do **not** copy or port code from unrelated projects.
- Integrate strictly through documented protocols (`agent-wechat-native` HTTP/SSE, `weixin_oc` HTTP long-poll, CLI stdio/JSON-RPC, MCP, OpenAI-compatible STT, Fish Audio TTS, DashScope Embedding).

### 3.3 Agent CLI Runtime & Isolation
- **Protocol-Agnostic Runtime Interface**: Define an internal `AgentRuntime` abstraction (session lifecycle, turn execution, streaming events, permission interception, cancellation). Do not assume all CLIs speak ACP (`agy` uses ACP/`stream-json`, `codex` uses `app-server`/`exec`, `claude` uses `stream-json`).
- **Isolated `agy` Data Directory**: Always start `agy` via an explicit configurable binary path (default `/root/.local/bin/agy`) with a dedicated `--app-data-dir` so daemon chats never pollute the administrator's interactive terminal `/resume` history.
- **Long-Lived Sessions**: Bind each WeChat conversation to its Agent session and reuse it indefinitely until `/reset`, engine switch, or unrecoverable session failure.
  - On group wake-up, inject missed un-awakened group messages since the last reply as incremental script-style context (`Sender: message`).
  - Persist recent chat logs in SQLite only as a fallback cold-start seed when switching CLIs or recovering a broken session.
  - Clean up retired CLI session caches on `/reset` to protect disk space.
- **Single Persona**: Maintain exactly **one** global Gemini persona and **one** default TTS voice. Do not implement multi-persona or multi-voice binding systems.

### 3.4 Security, Capability Profiles & Hard Denylist
- **Single Account, Two Profiles** (selected dynamically per inbound message):
  - `chat_public` (whitelisted DMs & all group chats): Allow `search_web`, rate-limited `image-generator` (nanobanana, bridged back via an allowlisted output directory), per-session read-only temporary media sandbox, and approved chat MCP tools. Deny terminal/shell, arbitrary filesystem access, browser, and host default customizations; run in an empty sandbox working directory.
  - `admin_private` (configured admin IDs in DM): Enable all available Antigravity capabilities directly.
- **No Interactive Confirmations**: Do **not** implement WeChat interactive confirmation prompts for dangerous actions. Security relies on strict profile boundaries plus the host-enforced denylist.
- **Host-Enforced Global Denylist** (enforced in Go code, never rely on prompts alone):
  - Never register or expose financial tools (red packets, transfers).
  - Never expose destructive daemon/account operations (logout, wipe credentials, shutdown) to any agent.
  - Block unauthorized access to host credential paths (e.g., `/opt/wechat-native/*token*`, `/root/.gemini/*oauth*`).
  - Redact all secrets/tokens from logs and errors; record every tool execution and permission denial in the audit log.

### 3.5 Peripherals & Graceful Degradation
- Never call LLM chat APIs directly and never build an internal image generator.
- Allowed lightweight peripheral HTTP services:
  1. **STT** (inbound voice → text, P0): Run before debounce; degrade to a placeholder note on error without blocking the chat.
  2. **TTS** (`wechat_send_voice` MCP tool, P1): Enforce 4 hard guardrails in Go — max character cap, text sanitization (strip Markdown/URLs/tags), per-session cooldown & daily cap, and automatic text fallback on failure.
  3. **Embedding** (memory search): Store vectors in SQLite BLOBs and compute cosine similarity in memory; automatically fall back to pure SQLite FTS5 if Embedding is disabled or unavailable.

### 3.6 Chat Pipeline, Memory & Scheduler
- **Output Humanization**: Support `[SKIP]` silence token (for probability-based group interjection), long-message split exemption (default >250 chars and admin technical outputs), regex Markdown cleanup, bounded bubble splitting (max bubbles cap), and logarithmic inter-message delay.
- **Memory Isolation**: Enforce `global`, `admin_private`, and `chat:<id>` scope boundaries strictly in Go storage queries — never trust model-supplied scope parameters without server-side validation.
- **Daemon-Owned Scheduler**: Persist one-shot timers and Cron jobs in SQLite within `wxagd` so schedules survive CLI/process restarts and work across all CLIs; expose via `schedule_create`, `schedule_list`, and `schedule_delete` MCP tools.
- **Reliability & Rollout**: Persist cursors/`sync_buf` and dedupe IDs; strictly serialize turns per chat; never blindly auto-retry non-idempotent outbound send calls; honor dry-run mode by intercepting all real channel sends while logging full outputs for WebUI inspection.

## 4. Coding & Verification Standards

- **Style**: Idiomatic Go, formatted with `gofmt`, explicit error wrapping (`fmt.Errorf("...: %w", err)`), structured logging via `log/slog`, and `context.Context` propagation on all I/O and subprocess calls.
- **Concurrency**: Guard shared state cleanly, bound goroutine lifetimes with contexts, and ensure graceful shutdown drains or cancels subprocesses cleanly without leaking zombies.
- **Testing**: Add unit tests for all security-critical and state-machine logic:
  - Capability profile selection & hard denylist enforcement
  - Memory scope isolation & FTS5 fallback
  - Debounce merging, deduplication & serialization per chat
  - Output humanization (`[SKIP]`, long-text exemption, regex cleanup, max bubble cap)
  - Scheduler persistence & next-run calculation
- **Pre-Completion Checks**: Before considering a task complete, always run:
  ```powershell
  go test ./...
  $env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"; go build ./...
  ```
- **Documentation Hygiene**: Keep `README.md`, `docs/`, commit messages, and code comments formal, self-contained, and free of personal nicknames or outdated project references.
