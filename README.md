# WeChat-Agent-Daemon

基于 Go 自研的个人微信 Agent 守护进程：统一接入 `agent-wechat-native` 与 `weixin_oc` 双微信渠道，以 `agy` / `codex` / `claude` 等 Agent CLI 作为对话与工具执行引擎，内置自研 SQLite 长期记忆、STT/TTS 语音能力、持久化定时调度器与中文管理 WebUI。

## 文档

- 需求规格方案：[docs/requirements.md](docs/requirements.md)
- 阶段开发路线图：[docs/roadmap.md](docs/roadmap.md)
- 外部协议契约：[docs/contracts.md](docs/contracts.md)

## 目录规划

```text
WeChat-Agent-Daemon/
├── cmd/
│   ├── wxagd/                  # 主守护进程入口
│   └── memory-import/         # 记忆数据离线清洗与导入工具
├── configs/                    # 配置模板
├── docs/
│   └── requirements.md         # 需求规格方案（v1.0 定稿版）
├── internal/
│   ├── channel/
│   │   ├── native/             # agent-wechat-native v4 渠道适配器
│   │   └── weixinoc/           # weixin_oc (ilinkai) 渠道适配器
│   ├── config/                 # 配置加载与校验
│   ├── mcp/                    # 本地 MCP Server（微信/记忆/语音/表情/定时工具）
│   ├── media/                  # STT / TTS 外设适配与轻量本地表情图库
│   ├── memory/                 # 自研 SQLite 长期记忆（Profile + FTS5 + 内存向量）
│   ├── pipeline/               # 白名单、群唤醒/概率插话、防抖、拟人化输出、试运行模式
│   ├── runtime/
│   │   ├── agy/                # Antigravity CLI 适配器（独立数据目录隔离）
│   │   ├── codex/              # Codex CLI 适配器
│   │   └── claude/             # Claude CLI 适配器
│   ├── scheduler/              # SQLite 持久化定时调度器
│   ├── store/                  # 核心 SQLite 存储（游标、去重、会话映射、流水、审计）
│   └── webui/                  # 管理员 WebUI HTTP 服务与静态资源内嵌
├── scripts/                    # 交叉编译与运维脚本
└── web/                        # WebUI 前端资源
```

## 本地交叉编译（Windows → Linux amd64）

```powershell
$env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o dist/wxagd ./cmd/wxagd
```
