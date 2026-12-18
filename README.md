# WeChat-Agent-Daemon

基于 Go 自研的个人微信 Agent 守护进程：统一接入 `agent-wechat-native` 与 `weixin_oc` 双微信渠道，以 `agy` / `codex` / `claude` 等 Agent CLI 作为对话与工具执行引擎，内置自研 SQLite 长期记忆、STT/TTS 语音能力、持久化定时调度器与中文管理 WebUI。

## 文档

- 需求规格方案：[docs/requirements.md](docs/requirements.md)（v1.1 修订版）
- 阶段开发路线图：[docs/roadmap.md](docs/roadmap.md)
- 外部协议契约：[docs/contracts.md](docs/contracts.md)

## 当前进度

- **阶段 0（已完成）**：已冻结 `agy acp --stdio`、`agent-wechat-native` v4.10.1 与 `weixin_oc` 协议契约（见 [docs/contracts.md](docs/contracts.md)）。
- **阶段 1（已完成）**：已完成脱敏日志（`internal/logging`）、配置校验与热重载（`internal/config`）、核心 SQLite 存储（`internal/store`）、作用域隔离混合记忆库（`internal/memory`）、守护进程入口（`cmd/wxagd`）、配置模板与 Linux 静态编译脚本。
- **阶段 2（下一步）**：实现 `AgentRuntime` 接口、`agy` ACP 运行时适配器、两档权限治理、生图媒体桥接与本地 MCP Server。

## 目录规划

```text
WeChat-Agent-Daemon/
├── cmd/
│   ├── wxagd/                  # 主守护进程入口
│   └── memory-import/         # 记忆数据离线清洗与导入工具
├── configs/
│   └── config.example.yaml     # 主配置模板
├── docs/
│   ├── requirements.md         # 需求规格方案（v1.1 修订版）
│   ├── roadmap.md              # 阶段开发路线图
│   └── contracts.md            # 外部协议契约（阶段 0 定案）
├── internal/
│   ├── channel/
│   │   ├── native/             # agent-wechat-native v4 渠道适配器
│   │   └── weixinoc/           # weixin_oc (ilinkai) 渠道适配器
│   ├── config/                 # 配置加载、校验与热重载
│   ├── logging/                # 结构化日志与敏感信息脱敏
│   ├── mcp/                    # 本地 MCP Server（微信/记忆/语音/表情/定时工具）
│   ├── media/                  # STT / TTS 外设适配与入站媒体沙箱
│   ├── memory/                 # 自研 SQLite 长期记忆（Profile + FTS5 + 内存向量）
│   ├── pipeline/               # 白名单、群唤醒/概率插话、防抖、拟人化输出、试运行模式
│   ├── runtime/
│   │   ├── agy/                # Antigravity CLI 适配器（独立数据目录隔离）
│   │   ├── codex/              # Codex CLI 适配器（阶段 7）
│   │   └── claude/             # Claude CLI 适配器（阶段 7）
│   ├── scheduler/              # SQLite 持久化定时调度器
│   ├── store/                  # 核心 SQLite 存储（游标、去重、会话映射、流水、审计）
│   └── webui/                  # 管理员 WebUI HTTP 服务与静态资源内嵌
├── scripts/
│   └── build-linux.ps1         # Windows → Linux amd64 静态交叉编译脚本
└── web/                        # WebUI 前端资源
```

## 构建与校验

```powershell
# 运行单元测试
go test ./...

# 校验配置模板
go run ./cmd/wxagd -check-config -config configs/config.example.yaml

# Windows → Linux amd64 纯静态交叉编译（输出 dist/wxagd-linux-amd64）
.\scripts\build-linux.ps1
```
