# wxagd contributor guide

`wxagd` is a self-hosted, single-admin WeChat daemon written in Go. Native and Weixin OC share a message pipeline. Any coding agent can work on this repository. Antigravity (`agy`) is the active runtime.

Check the code, [protocols](docs/contracts.md) and [memory rules](docs/memory-architecture.md) before editing.

## Implementation and handoff


- Use pure Go, SQLite and `gofmt`. Keep CGO disabled. Implement documented protocols independently. Use CLI runtimes and local MCP tools. Never call LLM chat APIs directly.
- Enforce identity, session and audience permissions in Go. Block financial actions, destructive operations and credential exposure. Redact audit logs for all tool calls and denials. Never retry an unconfirmed non-idempotent send.
- Add relevant tests for code changes. Respect the user's verification instructions. Standard checks are `go test ./...` and `go build ./...` with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` for the build. For docs only, check links and diffs.
- Report changes, verification results, remaining gaps and the next step.
