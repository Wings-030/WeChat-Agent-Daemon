# AGENTS.md

Guidance for coding agents working on **WeChat-Agent-Daemon** (`wxagd`).

## 1. Overview & Authoritative Docs

- **Project**: Lightweight, self-hosted, single-admin personal WeChat Agent daemon in **Go** (unified `agent-wechat-native` v4 + `weixin_oc` channels, Agent CLI runtime via local MCP server, SQLite memory/scheduler, STT/TTS peripherals, embedded Chinese WebUI).
- **Specs**: Read [docs/requirements.md](docs/requirements.md) (v1.5 — do not contradict Section 9 locked decisions without user approval), [docs/roadmap.md](docs/roadmap.md), and [docs/contracts.md](docs/contracts.md) before designing or implementing.
- **Current Engine Scope**: Build **Antigravity (`agy`)** first (`internal/runtime/agy`). Keep `AgentRuntime` protocol-agnostic, and leave `codex` and `claude` adapters deferred until Stage 7.

## 2. Delivery Roadmap

- **Stages 0–6, including 4.5, accepted** (2026-12-18). See [roadmap](docs/roadmap.md) and [identity and memory](docs/memory-architecture.md).
- Keep chat recall audience-scoped. Authenticated administrator WebUI inspection and export cover all contacts and groups. Optional data cleanup remains outside this repository.
- **Stage 7 (Deferred)**: `codex` and `claude` runtime adapters & per-session CLI routing.
- **Stage 8 (P2)**: Admin write ops (groups/contacts/moments), CLI fallback, import/export, idle icebreaker.

## 3. Repository Layout

```text
cmd/wxagd/                        # Main daemon entrypoint
configs/                          # Config templates (*.example.*)
docs/                            # Requirements v1.5, roadmap, memory design, and contracts
internal/
  channel/{native,weixinoc}/      # Unified Channel adapters
  config/                         # Loading, validation, hot-reload
  logging/                        # Structured logging with secret redaction
  mcp/                            # Local MCP server (WeChat, memory, voice, sticker, schedule)
  media/                          # STT/TTS HTTP clients & per-session media sandbox
  memory/                         # Scoped SQLite memory (Profile, FTS5, in-memory vectors)
  pipeline/                       # ACL, wake/probability, debounce, STT, humanization
  runtime/{agy,codex,claude}/     # AgentRuntime + policy/prompt (agy active; codex/claude deferred)
  scheduler/                      # Daemon-owned SQLite cron/one-shot scheduler
  store/                          # Core SQLite state (cursors, dedupe, sessions, logs, audit)
  webui/                          # Admin auth, REST API, //go:embed WebUI server
scripts/  web/                    # Cross-build scripts & embedded WebUI assets
```

## 4. Non-Negotiable Constraints

- **Go & Zero CGO**: Target VPS is `2 vCPU / 3.8 GiB RAM / ~4.4 GB free disk` (idle daemon ≤ 150 MiB RSS). Always keep `CGO_ENABLED=0` static Linux `amd64` cross-compilation working. Use pure-Go `modernc.org/sqlite` (FTS5); never add CGO, external vector DBs, or ONNX/Python runtimes.
- **Original implementation**: Write from scratch against documented protocols. Never copy unrelated third-party code, call LLM chat APIs directly, or build an internal image generator.
- **`agy` Runtime & Isolation**:
  - Launch `agy` via explicit configurable path (default `/root/.local/bin/agy`); isolate `chat_public` in a dedicated `--gemini-dir`/`--app-data-dir` so public/group chats never pollute interactive `/resume`, while `admin_private` defaults to sharing `/root/.gemini/antigravity-cli`.
  - Reuse sessions until `/reset`, engine switch, unrecoverable failure, or required privacy invalidation under FR-3.3. Clean retired caches on `/reset`. Inject missed group messages as incremental `Sender: message` context on wake-up. Keep cold-start history, group reply progress and Stage 4.5 memory consolidation progress separate.
  - Maintain exactly **one** global Gemini persona and **one** default TTS voice.
- **Security Profiles & Host-Enforced Denylist** (no WeChat interactive confirmations):
  - `chat_public` (whitelisted DMs & groups): empty sandbox cwd; allow `search_web`, rate-limited `image-generator` (allowlisted dir bridge), per-session read-only media sandbox, and approved chat MCP tools; deny shell, arbitrary FS, browser, and host customizations.
  - `admin_private` (Native administrator IDs or the sole QR-bound `weixin_oc` owner in DM): full Antigravity capabilities directly.
  - Hard denylist enforced in Go: never expose financial tools (red packets/transfers) or destructive account/daemon ops (logout/wipe/shutdown); block unauthorized credential paths (`/opt/wechat-native/*token*`, `/root/.gemini/*oauth*`); redact secrets from logs/errors and audit every tool call and denial.
- **Memory, Peripherals & Pipeline**:
  - Enforce `global` / `admin_private` / `chat:<id>` memory scopes strictly in Go queries; fall back to pure FTS5 when Embedding is unavailable.
  - STT runs before debounce with placeholder fallback; TTS (`wechat_send_voice`) enforces 4 Go guardrails (char cap, sanitization, cooldown/daily cap, text fallback).
  - Humanization: `[SKIP]` silence, >250-char & admin technical split exemption, Markdown regex strip, max bubble cap, logarithmic delay.
  - Reliability: persist cursors/`sync_buf` & dedupe IDs; serialize turns per chat; never blindly auto-retry non-idempotent sends; persist schedules in `wxagd` SQLite.

## 5. Coding & Verification Standards

- **Go Style**: Idiomatic Go, `gofmt`, `fmt.Errorf("...: %w", err)`, `log/slog`, `context.Context` on all I/O and subprocesses, clean teardown with no zombie processes.
- **Required Unit Tests**: Profile selection & denylist, memory scope isolation & FTS5 fallback, debounce/dedupe/per-chat serialization, output humanization, and scheduler persistence/next-run calculation.
- **Pre-Completion Checks**:
  ```powershell
  go test ./...
  $env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"; go build ./...
  ```
- **Docs Hygiene**: Keep `README.md`, `docs/`, commits, and code comments formal, self-contained, and free of personal nicknames or outdated project references.
