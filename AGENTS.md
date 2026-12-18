# wxagd contributor guide

`wxagd` is a self-hosted, single-admin WeChat daemon written in Go. Native and Weixin OC share a message pipeline. Any coding agent can work on this repository. Antigravity (`agy`) is the active runtime. Codex and Claude adapters are in [Future Plan](docs/future-plan.md).

## Start here

1. Read the latest user request. Check `git status -sb`, `git log -3 --oneline`, `git diff` and `git diff --cached`. Inspect relevant untracked files and preserve existing work.
2. Read the [README](README.md) for shipped features and the [development plan](docs/development.md) for scope and acceptance criteria. Check the code before reporting an item as implemented. Track acceptance separately.
3. Read the [architecture decisions](docs/architecture.md) and [protocol contracts](docs/contracts.md) before design or implementation. Get user approval before changing locked decisions.

## Where to work

| Task | Start with |
| --- | --- |
| [Contacts and profile](docs/contacts-and-profile.md), [forwarding](docs/forwarding.md) | `internal/channel/native/`, `internal/mcp/`, `internal/webui/`, `web/` |
| [Group replies](docs/group-replies.md) | `internal/pipeline/engine.go`, `internal/mcp/server.go`, `internal/channel/native/adapter.go` |
| [Sticker management](docs/sticker-center.md), [sticker replies](docs/sticker-replies.md) | `internal/mcp/server.go`, `internal/pipeline/engine.go`, `internal/pipeline/humanize.go` |
| [Identity and memory](docs/memory-architecture.md) | `internal/memory/`, `internal/store/`, `internal/runtime/prompt.go` |
| Startup, configuration, permissions and runtime | `cmd/wxagd/`, `internal/config/`, `internal/runtime/` |

## Implementation and handoff

- Use pure Go, SQLite and `gofmt`. Keep CGO disabled. Implement documented protocols independently. Use CLI runtimes and local MCP tools. Never call LLM chat APIs directly.
- Enforce identity, session and audience permissions in Go. Block financial actions, destructive operations and credential exposure. Redact audit logs for all tool calls and denials. Never retry an unconfirmed non-idempotent send.
- Add relevant tests for code changes. Respect the user's verification instructions. Standard checks are `go test ./...` and `go build ./...` with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` for the build. For docs only, check links and diffs.
- Report changes, verification results, remaining gaps and the next step. For work spanning sessions, update the relevant [development plan](docs/development.md) entry with progress and where to resume.
