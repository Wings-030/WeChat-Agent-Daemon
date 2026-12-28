# wxagd 外部协议契约

## 1. Antigravity CLI

运行时基线为 `agy 1.5.32`。通过 `agy acp --stdio` 使用 JSON-RPC 2.0，支持会话恢复、多模态输入、HTTP MCP 和宿主权限回调。

### 1.1 目录与权限

- **单账号运行**：所有会话共用 `runtime.agy.gemini_dir`、`runtime.agy.app_data_dir` 和 `runtime.agy.cwd`，只保留一套 agy 登录与全局对话存储。`agy` 将凭据文件 `antigravity-oauth-token-unified` 与 `antigravity-oauth-token-unified-session` 存储在 `<gemini-dir>/<app-data-dir>/` 内部；新建空白目录需通过 `agy acp --gemini-dir <dir> --app-data-dir <name> --login` 完成登录。
- **当轮权限**：启动参数统一为 `--include-default-customizations=true`，不使用 `--dangerously-skip-permissions`。Go 宿主在每次 `session/request_permission` 时核验本轮发送者权限。全局禁止规则同时检查外层调用和被包装的工具。管理员可使用其余宿主能力，普通用户默认拒绝。身份不落盘。
- **普通用户工具**：`execute` 仅接受 `mcp__wxagd__<工具名>` 或 `call_mcp_tool`（`ServerName=wxagd` 且有明确的 `ToolName`），并查询本轮 MCP 绑定的可用工具。MCP 执行时再次校验权限和目标。普通私聊和群聊可使用宿主工具 `search_web`，仍拒绝标记为 `execute`、`edit` 或 `delete` 的搜索请求。
- **AppArmor 沙箱降级发现**：目标主机内核开启 `kernel.apparmor_restrict_unprivileged_userns = 1`，导致 `agy acp --sandbox` 终端沙箱不可用并自动降级。因此普通会话严禁依赖 `--sandbox` 兜底，必须以 Go 宿主层 `session/request_permission` 默认拒绝为第一安全边界。

- **`/reset` 缓存清理**：调用 `session/close`（若有活跃会话），并清理 `<gemini-dir>/<app-data-dir>/conversations/<sessionId>.db` 及 `<gemini-dir>/<app-data-dir>/brain/<sessionId>/`。

### 1.2 ACP 调用顺序

| 方法 | 契约 |
| --- | --- |
| `initialize` | `protocolVersion: 1`，检查 `loadSession`、`promptCapabilities` 和 `mcpCapabilities.http`。 |
| `session/new` | 传入 `cwd`、`mcpServers` 和 `_meta.antigravity.systemPrompt.append`。保存 `result.sessionId`。 |
| `session/load` | 使用原 `sessionId`、`cwd` 和当前进程的 `mcpServers` 恢复会话。 |
| `session/set_model` | 传入 `sessionId` 与 `modelId`。 |
| `session/prompt` | 传入 `sessionId` 和 `prompt` 数组，支持 `text`、`image` 与 `audio` 内容块。仅拼接 `agent_message_chunk` 正文，忽略思考片段，记录工具和用量事件。结束时读取 `stopReason` 与 `usage`。 |
| `session/request_permission` | 用 `json.RawMessage` 原样回写请求 ID。仅选择 `allow_once` 或 `reject_once` 对应的 `optionId`。缺少匹配的单次选项时返回 `cancelled`，防止授权或拒绝跨发言人生效。 |
| `session/cancel`、`session/close` | 分别用于中断当前轮次和关闭会话。 |

同一进程复用 MCP 地址，每轮更新发送者、权限、媒体目录和渠道能力，结束即撤权。进程重建后重新挂载。反向 RPC 的 ID 可能是字符串，拒绝响应示例如下。

```json
   {"jsonrpc":"2.0","id":"1","result":{"outcome":{"outcome":"selected","optionId":"deny"}}}
```

### 1.3 账户额度与模型清单

在 sgroot 的 agy 1.6.0 实测 `usage --json`，读取 `command.data.groups[].buckets[]` 的 `window`、`remaining_fraction` 与可选 `reset_time`。额度为 CLI 默认登录账户的共享值。模型清单由 `agy models` 返回，首列为模型 ID。ACP 子命令未列出通用 `--effort` 参数，使用模型 ID 所带的推理档位。

调用前按本次模型 ID 的首段匹配额度组名称中的独立单词，只有唯一匹配时才使用该组。会话使用聊天覆盖或默认模型，记忆学习使用配置的默认模型，表情分析使用选定的识图模型。正常每 30 分钟查询一次。收到额度或限流错误时触发复查，分别退避 5 分钟或 1 分钟，无法匹配组时只对当前模型退避。

`runtime.agy.auto_quota` 默认开启。同一池按已耗尽窗口中最晚的重置时间复查，缺少重置时间的窗口按 24 小时计算。到期仍未恢复时按 5 分钟、30 分钟、2 小时退避，之后每 2 小时复查。多池共用一次查询，取各池最早的复查时间。查询失败保留已知熔断。额度和等待状态写入数据目录的 `agy-quota.json`，重启后沿用未到期的等待时间。

管理员通过 `POST /api/quota` 和 `X-Wxagd-Action: admin` 操作。请求体 `{"action":"refresh"}` 立即查询，`{"action":"release","group":"Gemini Models"}` 解除指定池本次熔断，未匹配到池的退避用 `model` 指定模型。解除后相同零余额快照不再拦截，新一轮耗尽或上游再次拒绝将重新触发保护。关闭开关仍可查询额度，不改变紧急暂停状态。

## 2. `agent-wechat-native` v4.10.1 协议契约

### 2.1 基础传输与错误处理

- **默认地址**：`http://127.0.0.1:6174`（仅允许 loopback HTTP 或已校验证书的 HTTPS，禁止跟随重定向）。
- **鉴权头**：所有 `/v1/*` 接口必须携带 `Authorization: Bearer <token>`；仅 `GET /health` 免鉴权。
- **统一错误体**：
  ```json
  {"error":{"code":"<snake_case>","retryable":false,"reason":"...","upstreamStatus":500}}
  ```
- **幂等键规则**：发送、登录、撤回等接口要求请求头 `Idempotency-Key`（长度 1–200，无控制字符/换行）。不确定结果时必须先查 `by-idempotency-key`，**严禁更换新 Key 盲目重发**。

### 2.2 核心接口清单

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
| | `GET /v1/accounts/{a}/messages` | read | 全账号消息搜索（仅管理员会话或受限使用） |
| 入站媒体 | `GET /v1/accounts/{a}/messages/{id}/media` | media | 查询消息关联的 `MediaAsset[]` 及缓存状态 |
| | `POST /v1/accounts/{a}/messages/{id}/media-transfers` | media | 触发缺失附件下载（`{messageId, assetId, quality:"best"}` → 202 `MediaJob`） |
| | `GET /v1/accounts/{a}/media-jobs/{id}` | media/send | 轮询媒体上传/下载/表情任务状态 |
| | `GET /v1/accounts/{a}/media/{assetId}/content` | media | 读取媒体二进制流（返回 `Content-Type` 与 `X-Source-Sha256`） |
| 出站发送 | `POST /v1/accounts/{a}/uploads` | send | `multipart/form-data`（字段 `file`）暂存附件 → 201 `OwnedMediaSource`（取 `id` 为 `sourceId`） |
| | `DELETE /v1/accounts/{a}/uploads/{id}` | send | 释放不再需要的暂存附件 |
| | `POST /v1/accounts/{a}/sends` | send(+read) | 统一发送入口（必带 `Idempotency-Key`，返回 202 `NativeSendIntent` 或 `MediaJob`） |
| | `GET /v1/accounts/{a}/sends/{id}` | send | 查询发送状态（`queued`/`submitting`/`accepted`/`failed`/`needs_review`/`cancelled`） |
| | `GET /v1/accounts/{a}/sends/by-idempotency-key?key=...` | send | 按幂等键反查既有发送任务 |
| 交互增强 | `GET /v1/accounts/{a}/sticker-collections` / `custom-stickers` / `sticker-packs` | media | 查询 Saved 自定义表情与已添加官方表情包（不自建本地图库） |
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
  - `type`：`1` 文本、`3` 图片、`34` 语音、`43` 视频、`47` 表情、`48` 位置、`49` 应用消息（`appMessageType`：`5` 链接、`6` 文件、`8` 分享表情、`19` 合并转发、`24` 微信笔记、`57` 引用回复）、`10000` 系统提示。
  - 微信笔记（`49/24`）映射为 `note`。入站消息和 MCP 消息查询优先使用 `summary.kind=note` 的 `title` 与 `excerpt`，缺失时使用上游文本预览。模型可见的文本标明预览范围。当前接口不提供全文或内嵌附件，`wechat_download_media` 对笔记返回 `unsupported`。
  - `mentions`：`{state: "known"|"unknown", userIds: string[], self: bool|null, all: bool|null}`——可直接判断群内是否 @ 机器人。
  - `quote`：`{serverId, type, state: "embedded"|"missing"|"unsupported"|"recalled", senderId?, senderName?, embeddedText?, embeddedImage?, embeddedSticker?}`——`state == "recalled"` 时自动剔除引用内容。
- **`POST /v1/accounts/{a}/sends` 请求体形态**：
  - 文本 / 引用 / @：`{"kind":"text","threadId":"...","text":"...","quote":{"messageId":"..."},"mentions":{"userIds":["..."]}}`（普通文本上限 64 KiB，引用回复上限 16 KiB）。
  - 群聊引用模式下，微信笔记等不支持引用的消息或无有效 `serverId` 的消息直接发普通文本，省略 `quote` 和 `mentions`。仅当首次提交被明确拒绝（HTTP 400 且错误码为 `unsupported_quote_type`）时，重新核验原消息和发送权限，用新幂等键提交一次普通文本。轮询失败或发送结果未知时不补发。
  - 媒体（图/文件/视频/语音）：`{"threadId":"...","kind":"image"|"file"|"video"|"voice","sourceId":"<upload_id>","imageQuality":"standard"}`。
  - 原生表情：`{"kind":"sticker","threadId":"...","source":{"kind":"saved"|"pack"|"prepared", ...}}`。

### 2.4 永久禁止向 Agent 暴露的路由（Go 硬黑名单）

- **资金类**：`POST .../messages/{id}/red-packet/open`、`POST .../messages/{id}/transfer/accept`、`POST .../messages/{id}/transfer/refuse`、`GET .../transfers`（写操作永不注册）。
- **高危账户/运维类**：`POST .../logout`、`POST .../auth/logout-local`、`POST .../forget-credentials`、`DELETE /v1/accounts/{a}`、`DELETE /v1/tokens/{id}` 及所有 daemon 关机/token 签发接口。

---

### 2.5 表情、相册与群交互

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

`sendmessage` 回执中的非零 `ret` 或 `errcode` 优先判为拒绝。仅含正整数 `message_id`（uint64 数字或十进制字符串）的回执也能确认发送，优先使用服务端 ID。兼容仅返回零状态码的旧回执，此时沿用 `client_id`。请求失败、空回执或缺少有效确认时停止后续气泡，不自动重发。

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
  - **入站下载**优先使用 `media.full_url`，仅接受配置的 CDN 路径下的地址或 HTTPS 的 `*.cdn.weixin.qq.com` 标准端口，不跟随重定向。备用请求为 `GET {cdn_base_url}/download?encrypted_query_param={param}`。每个附件最多下载 30 MiB，下载总时限为 60 秒，存在不同的备用地址时首次请求限时 30 秒。临时失败或切换备用地址时至多再发起一次 GET，不重试消息发送。
  - **入站解密**优先使用图片的 `aeskey`，也可从 `media.aes_key` 的 Base64 解码结果读取 16 字节原始密钥或 32 字节十六进制文本，按 AES-128-ECB 解密并去除 PKCS7 填充。仅在图片未提供密钥且未标记加密时，按文件头识别明文图片。下载失败日志记录媒体类型和错误分类，省略签名地址、密钥和本地路径。
- **运行约束**：
  - 必须持久化 `sync_buf` 与按用户维度的最新 `context_token`；缺少 `context_token` 时无法对该用户主动发消息。
  - **防抢拉约束**：渠道必须具备独立 `enabled` 开关，启用前严禁与其他客户端同时拉取同一账号的 `getupdates`。

---

## 4. 轻量外设 HTTP 契约速查（TTS / Embedding）

| 外设 | 协议形态与默认后端 | 故障降级策略 |
| --- | --- | --- |
| **记忆 Embedding** | OpenAI 兼容 `POST /v1/embeddings`（DashScope `text-embedding-v3`） | 关闭或报错时无缝降级为纯 SQLite FTS5 关键词检索 |
| **出站 TTS** | Fish Audio `s3-pro` HTTP 合成接口（单一默认 `reference_id` 音色） | 经 Go 四重护栏校验（字数上限、文本清洗、冷却与日限额）；合成或发送失败自动降级发送纯文本 |
