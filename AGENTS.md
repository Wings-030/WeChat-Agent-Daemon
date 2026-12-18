# Working on wxagd

wxagd is a self-hosted WeChat assistant. One Go process serves the embedded web console, manages SQLite storage and routes conversations through Antigravity CLI (agy).

## Where to start

- Check the request, working tree and recent commits. Preserve unrelated edits.
- Start with [README.md](README.md) for user workflows. Keep [README.zh-CN.md](README.zh-CN.md) in sync.
- Follow messages from `internal/channel` through `internal/pipeline` to `internal/runtime/agy`. Local tools live in `internal/mcp`. See [protocols](docs/contracts.md).
- Check `internal/store`, `internal/memory` and the [memory rules](docs/memory-architecture.md) for persistence and access changes.
- Edit startup in `cmd/wxagd`, settings in `internal/config` and `configs/config.example.yaml`, and deployment in `scripts/` and the root shell scripts.

## Development

- Keep pure Go, SQLite and native HTML, CSS and JavaScript. Reuse existing packages. Update `internal/webui` and `web/` together when changing APIs. Preserve the interactive memory graph and existing controls.
- Use the CLI for conversations. Discover available models and reasoning levels from agy. Avoid hard-coded catalogs.
- Enforce sender identity, tool permissions and memory visibility in Go. Recheck each turn in shared group sessions. Never grant a group private memories or carry administrator rights to another sender.
- Keep financial, destructive and credential restrictions intact. Redact tool and denial logs. Never retry a send with an unknown outcome.

## Verify and deliver

- Format Go changes with `gofmt`. Add focused tests. For broad changes run `go test ./...` and `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build ./...` unless the user specifies a narrower scope.
- Use `go run ./cmd/wxagd -preview` for isolated UI work. Run `python3 scripts/test-webui.py` with Playwright and Chromium for browser regression. Never test against real chats without approval.
- Check links and diffs for documentation. For deployment changes, check shell syntax and exercise failure paths in isolation.
- Keep commits focused. Check the staged diff for secrets and local data. Follow the requested Git identity, branch and push instructions. Report checks and any unverified behavior.
