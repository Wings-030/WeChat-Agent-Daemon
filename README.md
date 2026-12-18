# WeChat-Agent-Daemon

基于 Go 自研的个人微信 Agent 守护进程：统一接入 `agent-wechat-native` 与 `weixin_oc` 双微信渠道，以 `agy` / `codex` / `claude` 等 Agent CLI 作为对话与工具执行引擎，内置自研 SQLite 长期记忆、STT/TTS 语音能力、持久化定时调度器与中文管理 WebUI。

> **阶段 4.5 已验收通过**（2026-12-18）　阶段 5、阶段 6 代码已完成，待实机验收。[查看阶段记录](docs/roadmap.md)。

## 文档

- 需求规格方案：[docs/requirements.md](docs/requirements.md)（v1.5）
- 阶段开发路线图：[docs/roadmap.md](docs/roadmap.md)
- [统一身份与长期记忆设计](docs/memory-architecture.md)（阶段 4.5，已验收）
- 外部协议契约：[docs/contracts.md](docs/contracts.md)

## 首次部署

**启用渠道后，自动回复和 WebUI 主动发言都会实际发送到微信。** 示例配置默认关闭两个渠道。

1. 使用新数据目录和示例配置，首次启动自动建库。
2. 确认 Native 管理员 ID、私聊白名单和群聊规则。先确认没有其他自动回复程序在运行，再启用本服务。使用 `weixin_oc` 时，请确认同一账号没有其他客户端在轮询。
3. 先在测试会话确认实际收发，再逐步扩大范围。需要停止自动回复时，使用 WebUI 紧急暂停或管理员私聊指令 `/pause`。

## 管理控制台

控制台采用原生 HTML、CSS 和 JavaScript，通过 Go Embed 随守护进程分发。修改前端资源后需要重新编译并替换二进制文件。外观可跟随系统或手动切换深浅色，偏好保存在当前浏览器。

- **系统总览**显示运行时长、会话映射、长期记忆和双渠道状态。页面可见时约每 15 秒刷新状态，也可手动刷新。顶部可暂停或恢复自动回复。保存其他配置不会改变暂停状态。重启时读取 `daemon.paused`。
- **主动发言**支持选择已有会话或手动输入会话 ID。提交前请核对渠道与接收方。暂停自动回复后，手动发言仍可发送。
- **系统配置**支持搜索中文名称或配置字段、单项恢复默认值和批量放弃修改。切换分区会保留未保存的修改。密钥留空保留原值。全局并发上限保存后生效，已开始的回合继续执行。
- **Weixin OC** 仅用于管理员私聊。在总览扫码后自动绑定扫码者，重新扫码会替换原绑定。旧配置若未记录身份或存在多个 ID，请重新扫码一次。无需手动填写管理员 ID。
- **出站语音**默认关闭。在「系统配置 → 外设服务」填写 Fish Audio 密钥、默认音色 ID 并启用 TTS。Native 当前会话可使用 `wechat_send_voice(text)`。待合成文本会发送至所配置的服务，默认使用 `s3-pro`。默认每次最多 100 字，每个会话冷却 60 秒，所有会话每天共享 30 次合成额度。明确失败时改发文字，送达状态未知时不自动重发。
- **外设服务**允许分别设置 STT 和 Embedding 的 Base URL、模型 ID 和密钥。基础地址应包含服务所需的版本路径，客户端分别追加 `/audio/transcriptions` 和 `/embeddings`。切换服务商时请同时更换密钥，留空会沿用原密钥。
- **概率插话**可由群聊触发模式或独立开关启用。若只允许明确唤醒，请选择「@ 或前缀唤醒」并关闭概率插话开关。

## 消息恢复与工具调用

- 停用或换绑渠道会取消旧任务并丢弃该绑定尚未执行的消息。撤销管理员后，排队的旧权限指令将失效。已经完成的操作无法撤销。
- `/reset` 会阻止旧消息进入新上下文，保留历史日志和长期记忆。群聊按日志序号取最近 30 条入站消息，渠道受理回复后推进读取位置。
- 普通会话只能发送自己媒体沙箱里的文件。另允许发送本轮生成且位于当前 Agent 会话白名单目录的图片，渠道确认受理后才清理临时生成图。管理员文件不参与自动清理。
- WebUI 管理令牌变更会撤销原登录。配置文件清空令牌后使用随机临时令牌，需要重新配置令牌才能登录。
- 系统每小时清理过期去重记录和超过 7 天的已开始任务记录。未确认结果的任务不会自动重发。渠道受理仅表示请求被接受，无法证明对方已收到。

- 同一个 Agent 进程在连续对话中复用 MCP 地址。每轮按当前发言者与权限临时激活工具，结束后停用。重建进程时重新绑定地址。
- 首次启动创建数据库。Weixin OC 重新接收一条管理员消息才能取得按机器人账号隔离的回复凭据。Native 在本地事务提交后确认游标，Weixin OC 将整批消息、回复凭据与新同步位置一起提交。语音转写中断或等待合并时重启，渠道会从本账号的待处理记录继续，已保存的转写和入站流水不会重复写入。
- 恢复仍受当前准入规则、暂停状态和事件有效期限制。媒体记录保存本地沙箱路径，文件过期后无法还原。开始执行本地指令或调用 Agent 后，发送结果可能无法确定，中断的轮次不会自动重发。升级前已经丢失的消息无法通过新收件箱补回。

## 定时提醒与群交互

管理员可在 Native 或 OC 私聊中创建、查看或取消提醒。任务绑定创建者和当前窗口。一次性任务使用带时区的 RFC3339 时间，周期任务使用服务器本地时区的五字段 Cron，例如 `30 8 * * 1-5` 表示工作日 08:30。任务存放在 `wxagd.db`。暂停期间不领取任务，恢复后将错过的多个周期合并为一次。已领取但未确认的发送不会自动重试。

| 配置项 | 默认值 | 用途 |
| --- | --- | --- |
| `security.schedule_chats` | `[]` | 额外授权的 Native 会话 ID。仍需通过会话准入，群成员只能管理自己创建的任务。 |
| `access.chase_bot` | `{}` | 群 ID 到发言者 ID 列表的映射，匹配后直接唤醒，仍受限流约束。 |
| `pipeline.merge_album` | `true` | 在防抖窗口内合并同一发言者的图片。 |
| `pipeline.read_receipt` | `never` | 设为 `on_inbound` 后，对已准入的 Native 消息按会话版本标记已读。 |
| `pipeline.typing` | `true` | 私聊处理期间联动输入状态。 |

Native 另支持查询 Saved 表情、已添加的表情包、准备图片或 GIF 表情、视频与相册、名片与网页分享、群接龙和拍一拍。消息搜索、附件下载与撤回均校验会话归属。仅可撤回本账号发出的消息。

## 更正和遗忘记忆

- 发现事实冲突时，Agent 可通过 `memory_save` 的 `conflicts_with` 标记待确认事实。系统暂停常规召回。本人发送「更正为：新内容」后，Agent 可用 `replaces` 指定当前记忆 ID，提交与确认文本一致的内容。更正必须保持原有受众。查询过去的版本使用 `memory_search` 的 `history_only`。
- 先核对记忆 ID 和删除范围。发送 `/forget <记忆ID>` 直接执行本地遗忘，无需调用模型。此操作会删除该事实的全部版本、争议记录及同一来源消息产生的其他事实。只有原发言者在具有写权限的窗口可以操作。MCP 工具另需收到本人发送的「遗忘：记忆ID」。
- 相关窗口在下次使用前清理会话缓存并隔离旧历史。此操作不会撤回已发消息，也不会物理删除聊天流水和既有备份。恢复旧备份前必须另行保留和核对遗忘记录。

## 当前进度

- **阶段 0（已完成）**：已冻结 `agy acp --stdio`、`agent-wechat-native` v4.10.1 与 `weixin_oc` 协议契约（见 [docs/contracts.md](docs/contracts.md)）。
- **阶段 1（已完成）**：已完成脱敏日志（`internal/logging`）、配置校验与热重载（`internal/config`）、核心 SQLite 存储（`internal/store`）、作用域隔离混合记忆库（`internal/memory`）、守护进程入口（`cmd/wxagd`）、配置模板与 Linux 静态编译脚本。
- **阶段 2（已完成）**：已完成 `AgentRuntime` 与两档权限治理（`internal/runtime`）、`agy` ACP 运行时适配器（`internal/runtime/agy`，`chat_public` 物理隔离、`admin_private` 默认共享全局 `antigravity-cli`）、本地 HTTP MCP Server 与生图安全桥接（`internal/mcp`），并已在 `sgroot` 上使用官方 `agy acp --stdio` + `gemini-4-hydrogen-low` 完成实机冒烟验收。
- **阶段 3（已完成，待实流验证）**：已完成会话隔离媒体沙箱与入站 STT（`internal/media`）、统一渠道层与紧急暂停网关（`internal/channel`）、`agent-wechat-native` v4.10.1 适配器（`internal/channel/native`）、`weixin_oc` 长轮询与 CDN 加解密适配器（`internal/channel/weixinoc`）、以及防抖/唤醒/概率插话/本地指令/拟人化管线（`internal/pipeline`），并已集成至 `cmd/wxagd`。
- **阶段 4（代码已完成，待 `sgroot` 实流验证与灰度发布）**：已完成零构建内嵌中文 WebUI（`web/` + `internal/webui`，含令牌登录、健康总览与双渠道扫码、`weixin_oc` 独立启停、核心配置热保存与手动主动发言）。可选的数据清洗不在本仓库范围内，由外部按需处理。
- **阶段 4.5（已验收）**　按人物身份管理跨私聊、跨群记忆与关系。管理员 Native 和 OC 共享获准的长期记忆，各自保留独立 Agent 会话。写入时分级，按轮次或消息数整理，支持更正和遗忘。记忆中心可查询全局公开记录，核验 `admins.memory_owner` 双端绑定后可查看本人授权记录，新增、更正和遗忘本人 L4 私密记忆。新增时可设置到期时间或长期保留。遗忘会清除版本链、同来源记录及通过 `derived_from` 关联的摘要。
- **阶段 5（代码完成，待实机验收）**　实现出站 TTS 工具 `wechat_send_voice`、SQLite 持久化定时调度器（`schedule_*`）、原生表情增强与群交互增强。

- **阶段 6（代码已完成，待验收）**　系统总览展示 agy 共享额度、重置时间和调用统计。新增「05 流水与审计」「06 定时任务」「07 运维」三个独立栏目。支持会话模型档位、快捷指令、主动发言预设、记忆授权与导出、双端身份管理、空闲复盘、备份恢复和告警。详见[阶段 6 实现与验收清单](docs/roadmap.md#stage-6)。

## 目录规划

```text
WeChat-Agent-Daemon/
├── cmd/
│   └── wxagd/                  # 主守护进程入口
├── configs/
│   └── config.example.yaml     # 主配置模板
├── docs/
│   ├── requirements.md         # 需求规格方案（v1.5）
│   ├── roadmap.md              # 阶段开发路线图
│   ├── memory-architecture.md  # 阶段 4.5 记忆系统设计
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
│   ├── pipeline/               # 白名单、群唤醒/概率插话、防抖、拟人化输出
│   ├── runtime/
│   │   ├── agy/                # Antigravity CLI 适配器（独立数据目录隔离）
│   │   ├── codex/              # Codex CLI 适配器（阶段 7）
│   │   └── claude/             # Claude CLI 适配器（阶段 7）
│   ├── scheduler/              # SQLite 持久化定时调度器
│   ├── store/                  # 核心 SQLite 存储（收件箱、游标、去重、会话映射、流水、审计）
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

# 在目标 Linux 主机上运行单轮隔离 agy 冒烟测试（不连接微信渠道）
./wxagd-linux-amd64 -config configs/config.yaml -smoke-prompt "你好" -smoke-profile chat_public -smoke-model gemini-4-hydrogen-low
```
