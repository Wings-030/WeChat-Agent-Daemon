# WeChat-Agent-Daemon 外部协议契约（阶段 0 定案）

- **对应路线图**：[docs/roadmap.md](roadmap.md)（阶段 0：协议摸底与契约冻结）
- **日期**：2026-12-17
- **验证基线**：
  - Antigravity CLI：`agy 1.5.32`（实测于目标 Linux 主机 `/root/.local/bin/agy`）
  - 主微信通道：`agent-wechat-native` v4.10.1（`crates-v4.10.1`，对照 `interfaces/http/routes.txt`、`events.txt`、`native.generated.ts`）
  - 第二微信通道：`weixin_oc`（`https://ilinkai.weixin.qq.com` 与 `https://novac2c.cdn.weixin.qq.com/c2c`）

---

## 1. Antigravity CLI（`agy 1.5.32`）运行时契约

### 1.1 传输协议定案：采用 `agy acp --stdio`

经目标主机实测，`agy` 适配器**定案采用 ACP（Agent Client Protocol）标准 JSON-RPC 2.0 over stdio**，不采用 `agy --print --output-format stream-json`，原因如下：

1. **目录与定制隔离参数仅存在于 `agy acp`**：`agy 1.5.32` 主命令无 `--app-data-dir` 与 `--include-default-customizations`；仅 `agy acp` 提供 `--gemini-dir`、`--app-data-dir`、`--include-default-customizations`、`--sandbox`、`--dangerously-skip-permissions` 与 `--process-per-session`。
2. **完整长会话生命周期**：原生支持 `session/new`、`session/load`（已实测进程重启后跨进程恢复上下文）、`session/close`、`session/cancel` 与 `session/set_model`。
3. **宿主层权限审批回调**：服务端在执行工具前通过 `session/request_permission` 回调客户端，Go 宿主层可强制实施默认拒绝与白名单审批。
4. **原生能力完备**：支持 `_meta.antigravity.systemPrompt.append` 注入单一 Gemini 人格、`promptCapabilities: {image, audio, embeddedContext}` 多模态输入及 `mcpCapabilities: {http: true}` 本地 HTTP MCP Server 挂载。

### 1.2 进程隔离与 OAuth 凭据机制（实测关键发现）

- **OAuth 凭据位置**：`agy` 将凭据文件 `antigravity-oauth-token-unified` 与 `antigravity-oauth-token-unified-session` 存储于 `<gemini-dir>/<app-data-dir>/` 目录内部，而非共享于 `<gemini-dir>/` 根目录。新建空白 `--app-data-dir` 需通过官方交互命令 `agy acp --gemini-dir <dir> --app-data-dir <name> --login` 完成 Google 登录，否则调用 `session/new` 会返回错误 `-32000 Authentication required`。
- **物理隔离验证**：使用独立 `--app-data-dir` 后，会话数据库 `conversations/<sessionId>.db`、`brain/<sessionId>/`、`conversation_summaries.db` 均落盘于独立目录，管理员交互目录 `/root/.gemini/antigravity-cli/conversations/` 零写入，彻底不污染 `/resume` 列表。
- **AppArmor 沙箱降级发现**：目标主机内核开启 `kernel.apparmor_restrict_unprivileged_userns = 1`，导致 `agy acp --sandbox` 终端沙箱不可用并自动降级。因此 **`chat_public` 严禁依赖 `--sandbox` 兜底，必须以 Go 宿主层 `session/request_permission` 默认拒绝为第一安全边界**。
- **两档启动参数设计**：

| 权限档位 | `--gemini-dir` | `--app-data-dir` | 定制加载 | 权限模式 | 工作目录 (`cwd`) |
| --- | --- | --- | --- | --- | --- |
| `chat_public` | 独立目录（如 `/var/lib/wxagd/agy-public-gemini`，不含个人 `config/`） | `wxagd-public` | `--include-default-customizations=false` | Go 宿主在 `session/request_permission` 默认拒绝，仅放行白名单工具 | 空沙箱目录 |
| `admin_private` | `/root/.gemini`（共享管理员个人 Rules/Skills/Plugins） | `antigravity-cli`（默认共享管理员全局对话与登录态；也可按需改为独立目录） | `--include-default-customizations=true` | `--dangerously-skip-permissions`（Go MCP 层仍强制执行全局硬黑名单） | 管理员配置的工作目录 |

- **`/reset` 缓存清理**：调用 `session/close`（若有活跃会话），并清理 `<gemini-dir>/<app-data-dir>/conversations/<sessionId>.db` 及 `<gemini-dir>/<app-data-dir>/brain/<sessionId>/`。

### 1.3 ACP JSON-RPC 2.0 报文契约（实测样例）

> **实现注意**：服务端反向发起的 RPC 请求（如 `session/request_permission`）中 `id` 为 **JSON 字符串**（如 `"1"`），客户端请求 `id` 可为整数；Go 协议层必须使用 `json.RawMessage` 原样保留并回写 `id`。

1. **`initialize`（握手）**：
   ```json
   {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{},"clientInfo":{"name":"wxagd","version":"0.1.0"}}}
   ```
   关键返回能力：
   - `agentCapabilities.loadSession`: `true`
   - `agentCapabilities.promptCapabilities`: `{"image":true,"audio":true,"embeddedContext":true}`
   - `agentCapabilities.mcpCapabilities`: `{"http":true}`
   - `agentCapabilities._meta.antigravity`: `{"tier":true,"systemPrompt":{"append":true},"autoReview":true,"turnUsage":true}`

2. **`session/new`（新建会话 + 人格注入 + MCP 挂载）**：

   同一存活进程复用已挂载的 MCP 地址。每轮开始前更新发送者、权限、媒体目录和渠道能力，结束时撤销授权。进程更换后通过 `session/new` 或 `session/load` 挂载新地址。
   ```json
   {
     "jsonrpc": "2.0",
     "id": 2,
     "method": "session/new",
     "params": {
       "cwd": "/var/lib/wxagd/sandbox/empty",
       "mcpServers": [],
       "_meta": {
         "antigravity": {
           "systemPrompt": {
             "append": "<单一 Gemini 人格 + Profile 上下文>"
           }
         }
       }
     }
   }
   ```
   返回 `result.sessionId`、`result.models`（含 20 个模型档位，默认 `gemini-4-neon-high`）、`result.modes` 与 `result._meta.antigravity.tier`。

3. **`session/load`（跨进程恢复长会话）**：
   ```json
   {"jsonrpc":"2.0","id":2,"method":"session/load","params":{"sessionId":"<saved-session-id>","cwd":"<cwd>","mcpServers":[]}}
   ```

4. **`session/set_model`（按会话切换模型/思考档位）**：
   ```json
   {"jsonrpc":"2.0","id":3,"method":"session/set_model","params":{"sessionId":"<sid>","modelId":"gemini-4-neon-high"}}
   ```

5. **`session/prompt`（执行一轮对话与流式通知）**：
   ```json
   {"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"<sid>","prompt":[{"type":"text","text":"..."}]}}
   ```
   流式通知 `method: "session/update"` 的 `params.update.sessionUpdate` 关键类型：
   - `agent_thought_chunk`：思考过程片段（不发给微信用户）
   - `agent_message_chunk`：正文输出片段（`content.type == "text"`，拼接为最终回复）
   - `tool_call` / `tool_call_update`：工具调用状态追踪与审计记录
   - `usage_update`：上下文与单轮 token 用量（`_meta.antigravity.turnUsage`）
   - 最终响应：`result.stopReason`（如 `"end_turn"`）与 `result.usage`。

6. **`session/request_permission`（服务端→客户端权限拦截回调）**：
   服务端请求示例：
   ```json
   {
     "jsonrpc": "2.0",
     "id": "1",
     "method": "session/request_permission",
     "params": {
       "sessionId": "<sid>",
       "toolCall": {
         "toolCallId": "call_...",
         "name": "run_command",
         "args": {"CommandLine": "echo hi"},
         "status": "pending",
         "kind": "execute"
       },
       "options": [
         {"optionId": "allow", "name": "Allow", "kind": "allow_once"},
         {"optionId": "deny", "name": "Deny", "kind": "reject_once"}
       ]
     }
   }
   ```
   Go 宿主层拒绝响应示例：
   ```json
   {"jsonrpc":"2.0","id":"1","result":{"outcome":{"outcome":"selected","optionId":"deny"}}}
   ```
   放行响应则回写 `kind` 为 `allow_once` 的 `optionId`（如 `"allow"`）。

---

### 1.4 账户额度与模型清单（2026-12-18）

在 sgroot 的 agy 1.6.0 实测 `usage --json`，读取 `command.data.groups[].buckets[]` 的 `window`、`remaining_fraction` 与可选 `reset_time`。额度为 CLI 默认登录账户的共享值。模型清单由 `agy models` 返回，首列为模型 ID。ACP 子命令未列出通用 `--effort` 参数，使用模型 ID 所带的推理档位。

## 2. `agent-wechat-native` v4.10.1 协议契约

### 2.1 基础传输与错误处理

- **默认地址**：`http://127.0.0.1:6174`（仅允许 loopback HTTP 或已校验证书的 HTTPS，禁止跟随重定向）。
- **鉴权头**：所有 `/v1/*` 接口必须携带 `Authorization: Bearer <token>`；仅 `GET /health` 免鉴权。
- **统一错误体**：
  ```json
  {"error":{"code":"<snake_case>","retryable":false,"reason":"...","upstreamStatus":500}}
  ```
- **幂等键规则**：发送、登录、撤回等接口要求请求头 `Idempotency-Key`（长度 1–200，无控制字符/换行）。不确定结果时必须先查 `by-idempotency-key`，**严禁更换新 Key 盲目重发**。

### 2.2 核心接口清单（P0 / P1）

| 能力域 | 方法与路径 | Scope | 关键请求/响应说明 |
| --- | --- | --- | --- |
| 健康与状态 | `GET /health` | none | 守护进程存活探测 |
| | `GET /v1/status` | read | 守护进程版本、状态与数据目录 |
| | `GET /v1/accounts` | read | 账号列表及连接/登录状态 |
| | `GET /v1/accounts/{a}/capabilities` | read | 账号媒体大小上限与支持能力 |
| 连接与扫码 | `POST /v1/accounts/{a}/connect` | login | 使用已保存登录态重连（202 `NativeOperation`） |
| | `POST /v1/accounts/{a}/auth/login` | login | 启动登录（`LoginRequest`: `strategy`/`allowQr`/`forceQr`/`timeoutSeconds` → 202 `NativeOperation`） |
| | `GET /v1/accounts/{a}/account-operations/{id}` | varies | 轮询操作状态（`awaiting_scan`/`awaiting_approval`/`succeeded`/`failed`） |
| | `GET /v1/accounts/{a}/account-operations/{id}/qr` | login | 获取当前登录二维码（`image/png`） |
| 事件流与游标 | `GET /v1/accounts/{a}/events?after=<dec>&limit=<1..200>` | read | JSON 分页补读事件，返回 `{items, nextCursor}` |
| | `GET /v1/accounts/{a}/events/stream?after=<dec>` | read | SSE 实时流（`Accept: text/event-stream`，支持 `Last-Event-ID`，服务端每 15s 发注释心跳，建议读空闲超时 45s；`event: error` 且 `code == "event_cursor_expired"` 视为 410 游标过期） |
| | `POST /v1/accounts/{a}/consumers/{consumer}/ack` | read | 提交 `{"cursor":"<dec>"}` 登记消费位点（不标已读） |
| 消息与会话读 | `GET /v1/accounts/{a}/threads` | read | 会话列表（`NativeThread`，群聊 ID 以 `@chatroom` 结尾） |
| | `GET /v1/accounts/{a}/threads/{id}` | read | 单个会话详情（含 `readStateVersion`） |
| | `GET /v1/accounts/{a}/threads/{thread}/messages` | read | 指定会话消息列表（最新优先） |
| | `GET /v1/accounts/{a}/messages/{id}` | read | 读取单条完整 `NativeMessage` |
| | `GET /v1/accounts/{a}/messages` | read | 全账号消息搜索（仅 `admin_private` 或受限使用） |
| 入站媒体 | `GET /v1/accounts/{a}/messages/{id}/media` | media | 查询消息关联的 `MediaAsset[]` 及缓存状态 |
| | `POST /v1/accounts/{a}/messages/{id}/media-transfers` | media | 触发缺失附件下载（`{messageId, assetId, quality:"best"}` → 202 `MediaJob`） |
| | `GET /v1/accounts/{a}/media-jobs/{id}` | media/send | 轮询媒体上传/下载/表情任务状态 |
| | `GET /v1/accounts/{a}/media/{assetId}/content` | media | 读取媒体二进制流（返回 `Content-Type` 与 `X-Source-Sha256`） |
| 出站发送 | `POST /v1/accounts/{a}/uploads` | send | `multipart/form-data`（字段 `file`）暂存附件 → 201 `OwnedMediaSource`（取 `id` 为 `sourceId`） |
| | `DELETE /v1/accounts/{a}/uploads/{id}` | send | 释放不再需要的暂存附件 |
| | `POST /v1/accounts/{a}/sends` | send(+read) | 统一发送入口（必带 `Idempotency-Key`，返回 202 `NativeSendIntent` 或 `MediaJob`） |
| | `GET /v1/accounts/{a}/sends/{id}` | send | 查询发送状态（`queued`/`submitting`/`accepted`/`failed`/`needs_review`/`cancelled`） |
| | `GET /v1/accounts/{a}/sends/by-idempotency-key?key=...` | send | 按幂等键反查既有发送任务 |
| P1 交互增强 | `GET /v1/accounts/{a}/sticker-collections` / `custom-stickers` / `sticker-packs` | media | 查询 Saved 自定义表情与已添加官方表情包（不自建本地图库） |
| | `POST /v1/accounts/{a}/sticker-preparations` / `custom-stickers` | send | 预处理图片/GIF 为原生表情或加入 Saved 收藏（202 `MediaJob`） |
| | `PUT /v1/accounts/{a}/threads/{id}/typing` | send | 私聊发送/取消输入状态（best-effort） |
| | `POST /v1/accounts/{a}/threads/{thread}/read-state` | read-state | 按 `expectedVersion` 标记已读 |
| | `POST /v1/accounts/{a}/messages/{id}/recall` | send | 撤回己方消息（必带 `Idempotency-Key` 与 `serverId`） |

### 2.3 关键数据结构要点

- **核心消费事件（`NativeEvent.kind`）**：
  - `message.committed`：`{direction: "incoming"|"outgoing", messageId, origin, threadId}`——主入站触发源，收到后调 `GET /v1/accounts/{a}/messages/{messageId}` 获取正文与元数据。
  - `message.recalled`：`{messageId?, serverId, threadId, origin, observedAt, recalledAt?, removed?}`——用于从防抖队列与上下文缓存剔除已撤回消息。
  - `message.updated`：`{messageId, threadId, direction, origin, change?}`（如 `file_upload_completed`、`voice_note_finished`）。
  - `media.ready`、`job.updated`、`send.updated`、`account.connection`（`state: renewed|auth_required|connection_unavailable`）、`account.updated`。
- **`NativeMessage` 关键字段**：
  - `type`：`1` 文本、`3` 图片、`34` 语音、`43` 视频、`47` 表情、`48` 位置、`49` 应用消息（`appMessageType`：`5` 链接、`6` 文件、`8` 分享表情、`19` 合并转发、`57` 引用回复）、`10000` 系统提示。
  - `mentions`：`{state: "known"|"unknown", userIds: string[], self: bool|null, all: bool|null}`——可直接判断群内是否 @ 机器人。
  - `quote`：`{serverId, type, state: "embedded"|"missing"|"unsupported"|"recalled", senderId?, senderName?, embeddedText?, embeddedImage?, embeddedSticker?}`——`state == "recalled"` 时自动剔除引用内容。
- **`POST /v1/accounts/{a}/sends` 请求体形态**：
  - 文本 / 引用 / @：`{"kind":"text","threadId":"...","text":"...","quote":{"messageId":"..."},"mentions":{"userIds":["..."]}}`（普通文本上限 64 KiB，引用回复上限 16 KiB）。
  - 媒体（图/文件/视频/语音）：`{"threadId":"...","kind":"image"|"file"|"video"|"voice","sourceId":"<upload_id>","imageQuality":"standard"}`。
  - 原生表情：`{"kind":"sticker","threadId":"...","source":{"kind":"saved"|"pack"|"prepared", ...}}`。

### 2.4 永久禁止向 Agent 暴露的路由（Go 硬黑名单）

- **资金类**：`POST .../messages/{id}/red-packet/open`、`POST .../messages/{id}/transfer/accept`、`POST .../messages/{id}/transfer/refuse`、`GET .../transfers`（写操作永不注册）。
- **高危账户/运维类**：`POST .../logout`、`POST .../auth/logout-local`、`POST .../forget-credentials`、`DELETE /v1/accounts/{a}`、`DELETE /v1/tokens/{id}` 及所有 daemon 关机/token 签发接口。

---

### 阶段 5 协议补充

以下字段按 v4.10.1 的 `interfaces/http/routes.txt` 与 `packages/shared/src/native.generated.ts` 对照，尚待实机验证。

- 消息正文读取 `body`，存在 `recall` 时屏蔽内容。按会话路径使用 `search` 查询。撤回仅使用宿主读取的原始 `serverId`，轮询 `account-operations/{id}`。
- 已读使用 `expectedVersion`，输入状态使用 `active`。已添加表情包使用 `sticker-packs?membership=added`，包内表情读取 `sticker-packs/{id}/stickers`。
- 预处理表情使用 `sticker-preparations`，发送时使用 `source.preparationId`。媒体任务读取 `state`，发送意图读取 `status`。
- `media_batch` 接受 2 至 99 项，至少 3 项才可启用 `asSet`。其他发送类型包括 `contact_card`、`share`、`group_note` 与 `pat`。

## 3. `weixin_oc`（`ilinkai.weixin.qq.com`）协议契约

本项目将该渠道限定为管理员私聊。扫码确认时将 `ilink_user_id` 与机器人凭据一起保存，入站以 `from_user_id` 核对绑定者。缺失身份时拒绝绑定，重新确认时替换旧绑定。

### 3.1 基础地址与公共请求头

- **API 基址**：`https://ilinkai.weixin.qq.com`（登录确认后若返回 `baseurl` 则以其为准）。
- **CDN 基址**：`https://novac2c.cdn.weixin.qq.com/c2c`。
- **公共请求头**：
  - `Content-Type: application/json`
  - `AuthorizationType: ilink_bot_token`
  - `X-WECHAT-UIN: <base64(随机 uint32 十进制字符串)>`
  - 需鉴权接口附加：`Authorization: Bearer <bot_token>`
- **公共请求体字段**：`base_info: {"channel_version": "wxagd"}`。

### 3.2 核心端点清单

| 端点 | 方法 | 鉴权 | 超时建议 | 请求与响应要点 |
| --- | :---: | :---: | :---: | --- |
| `ilink/bot/get_bot_qrcode` | `GET` | 否 | 15s | Query `bot_type=3` → 返回 `qrcode`、`qrcode_img_content` |
| `ilink/bot/get_qrcode_status` | `GET` | 否 | 35s | Query `qrcode=...`，额外带头 `iLink-App-ClientVersion: 1` → `status` 为 `wait`/`scaned`/`confirmed`/`expired`/`cancel`；`confirmed` 返回 `bot_token`、`ilink_bot_id`、`ilink_user_id`、`baseurl` |
| `ilink/bot/getupdates` | `POST` | 是 | ≥35s | Body `{"base_info":{...},"get_updates_buf":"<sync_buf>"}` → 返回新 `get_updates_buf` 与 `msgs[]`；**错误码 `-14` 表示会话超时**，须清空 `sync_buf` 与旧 `context_token` |
| `ilink/bot/sendmessage` | `POST` | 是 | 15s | Body `{"base_info":{...},"msg":{"from_user_id":"","to_user_id":"<uid>","client_id":"<uuid32>","message_type":2,"message_state":2,"context_token":"<token>","item_list":[...]}}` |
| `ilink/bot/getuploadurl` | `POST` | 是 | 15s | Body `{"filekey":"...","media_type":1\|2\|3,"to_user_id":"...","rawsize":N,"rawfilemd5":"<hex>","filesize":<aes_padded_size>,"no_need_thumb":true,"aeskey":"<32hex>","base_info":{...}}` → 返回 `upload_full_url` 或 `upload_param` |
| `ilink/bot/getconfig` | `POST` | 是 | 15s | Body `{"ilink_user_id":"<uid>","context_token":"<token>","base_info":{...}}` → 返回 `typing_ticket` |
| `ilink/bot/sendtyping` | `POST` | 是 | 15s | Body `{"ilink_user_id":"<uid>","typing_ticket":"<ticket>","status":1\|2,"base_info":{...}}`（`1`=正在输入，`2`=取消） |

### 3.3 消息项类型与 CDN 媒体加解密

- **`item_list[].type` 常量**：
  - `1`：文本（`text_item: {"text": "..."}`；可能带 `ref_msg: {"message_item": {...}}` 引用）
  - `2`：图片（`image_item: {"media": {...}, "mid_size": <cipher_len>}`，入站可能自带 `image_item.aeskey`）
  - `3`：语音（`voice_item: {"media": {...}, "text"?: "..."}`）
  - `4`：文件（`file_item: {"media": {...}, "file_name": "...", "len": "<raw_size_str>"}`）
  - `5`：视频（`video_item: {"media": {...}, "video_size": <cipher_len>}`）
- **上传媒体类型（`getuploadurl.media_type`）**：`1` 图片、`2` 视频、`3` 文件。
- **CDN 加解密规范（AES-128-ECB + PKCS7）**：
  - **出站上传**：生成 16 字节随机 AES 密钥（32 字符 hex）与 `filekey` → 明文做 PKCS7（16 字节块）填充并 AES-128-ECB 加密 → `POST` `Content-Type: application/octet-stream` 至 `upload_full_url`（若无则 `{cdn_base_url}/upload?encrypted_query_param={upload_param}&filekey={filekey}`）→ 从响应头 `x-encrypted-param` 取得下载句柄 → 发送消息时填入 `media: {"encrypt_query_param": "<x-encrypted-param>", "aes_key": "<base64(aes_key_hex)>", "encrypt_type": 1}`。
  - **入站下载**：`GET {cdn_base_url}/download?encrypted_query_param={param}` → 解析 `aes_key`（Base64 解码后：16 字节直接作密钥；32 字节 ASCII hex 再 hex 解码得 16 字节）→ AES-128-ECB 解密并去除 PKCS7 填充。
- **运行约束**：
  - 必须持久化 `sync_buf` 与按用户维度的最新 `context_token`；缺少 `context_token` 时无法对该用户主动发消息。
  - **防抢拉约束**：渠道必须具备独立 `enabled` 开关，启用前严禁与其他客户端同时拉取同一账号的 `getupdates`。

---

## 4. 轻量外设 HTTP 契约速查（STT / TTS / Embedding）

| 外设 | 阶段 | 协议形态与默认后端 | 故障降级策略 |
| --- | :---: | --- | --- |
| **入站 STT** | P0 | OpenAI Whisper 兼容 `POST /v1/audio/transcriptions`（`multipart/form-data`: `file` + `model=FunAudioLLM/SenseVoiceSmall`） | 超时或报错时生成 `[语音消息转写失败]` 占位文本，不阻塞对话与防抖队列 |
| **记忆 Embedding** | P0 | OpenAI 兼容 `POST /v1/embeddings`（DashScope `text-embedding-v3`） | 关闭或报错时无缝降级为纯 SQLite FTS5 关键词检索 |
| **出站 TTS** | P1 | Fish Audio `s3-pro` HTTP 合成接口（单一默认 `reference_id` 音色） | 经 Go 四重护栏校验（字数上限、文本清洗、冷却与日限额）；合成或发送失败自动降级发送纯文本 |
