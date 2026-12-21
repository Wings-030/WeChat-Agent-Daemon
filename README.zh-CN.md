# WeChat Agent Daemon

[English](README.md) · 简体中文

WeChat Agent Daemon 是一款可在 Linux 上自行部署的微信 AI 助手，也是 [Agent WeChat](https://github.com/thisnick/agent-wechat) 的下游项目。Agent WeChat 负责连接微信和收发消息，本项目通过 Antigravity CLI（`agy`）生成回复，并提供网页控制台来管理助手。

## 主要功能

| 功能 | 使用方式 |
| --- | --- |
| 微信登录 | 在控制台复用本机 Agent WeChat 已登录的账号，或扫码登录。选好账号即可启用渠道，无需编辑配置文件。 |
| 私聊与群聊 | 指定哪些好友和群聊可以收到回复。群里可以只在有人 @ 助手或使用唤醒词时回复，也可以允许助手偶尔主动接话。 |
| 群聊权限 | 在允许接入的 Native 群聊中，助手每轮都会核对发送者的微信 ID。管理员 ID 在任何聊天里都保留完整工具权限，其他成员仍为受限的普通身份。 |
| 助手设置 | 调整回复语气，从 `agy` 实际提供的模型和推理档位中选择，也可以为常见问题设置快捷回复。 |
| 聊天指令 | 在控制台查看六条内置指令和自定义快捷回复。在微信中发送 `/help`，即可查看自己有权使用的指令。 |
| 长期记忆 | 搜索已保存的信息，在交互式星图中查看关联，也可以更正、遗忘或导出记忆。群聊回复只使用允许群成员查看的记忆。 |
| 主动发言与提醒 | 发送前可以预览和修改助手起草的消息。提醒可以只发一次，也可以定期发送，例如每周一上午 9 点按服务器时间提醒。 |
| 微信管理 | 通过 Native 渠道管理联系人、好友申请、标签和表情，并查看操作记录。 |
| 语音消息与回复 | 收到的语音会直接作为音频交给 `agy` 理解，也可以选用语音回复。 |
| Linux 服务管理 | 使用配套脚本安装、更新或卸载服务。更新后如果启动检查失败，脚本会自动恢复上一版。 |
| 运行与备份 | 查看渠道状态、AI 剩余额度和消息记录，随时暂停自动回复，设置自动备份。 |

在控制台修改 TTS 或向量服务的协议、主机或端口时，须重新输入 API Key。仅修改路径时可以留空沿用原密钥。

**数据与隐私。** 聊天记录、记忆和任务保存在本机的 SQLite 数据库中。提问和相关上下文会发送给 AI 服务。启用语音回复或向量服务后，相应内容也会发送给所选服务商。

## 环境要求

请先自行安装以下两个工具，并使用同一个普通 Linux 用户运行它们和本项目。

- **Antigravity CLI**（`agy`）负责运行 AI 助手。请确认可以在终端直接运行 `agy`。
- **Agent WeChat**（`wx`）通过 Native 渠道接入微信好友和群聊。请按照[上游安装指南](https://thisnick.github.io/agent-wechat/start/install/)安装。如果服务已经运行，保持现状即可。首次使用可执行 `wx daemon install` 启动服务。

还需要 Git、Go 1.27.4 或更高版本（只在编译机器上需要）、`flock` 和 systemd 用户服务。

## 在 Linux 上安装

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

安装脚本会编译程序、根据[配置模板](configs/config.example.yaml)生成配置，并启动用户服务。脚本会为当前用户启用 linger，让服务随系统启动，退出终端后也能继续运行。首次安装时两个微信渠道均关闭。

如果服务器没有 Go 工具链，或者你想在别的机器上编译好再上传，请改用[手动部署预编译二进制](#手动部署预编译二进制)。

## 手动部署预编译二进制

如果服务器没有 Go 工具链，或者你想在别的机器上编译一次再复制过去，可以按下面的步骤操作。示例以 x86-64 Linux 服务器和普通部署用户为例，请把 `user@SERVER` 和 `/home/user` 换成实际值。

### 1. 编译二进制

在有 Go 1.27.4 或更高版本的机器上，于仓库根目录执行：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=prebuilt -X main.commit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +%FT%TZ)" \
  -o dist/wxagd-linux-amd64 ./cmd/wxagd
```

在 Windows PowerShell 中可以直接使用仓库里的脚本，它会设置目标平台和构建信息：

```powershell
./scripts/build-linux.ps1 -Output dist/wxagd-linux-amd64
```

产物是关闭 CGO 的静态二进制。记录它的 SHA-256，上传后核对：`sha256sum dist/wxagd-linux-amd64`（PowerShell：`Get-FileHash dist/wxagd-linux-amd64 -Algorithm SHA256`）。

### 2. 上传文件

先在服务器上创建安装目录：

```bash
ssh user@SERVER 'mkdir -p ~/.local/share/wxagd/current/data ~/.config/systemd/user'
```

从编译机上传二进制、配置模板和用户服务单元：

```bash
scp dist/wxagd-linux-amd64 user@SERVER:/home/user/.local/share/wxagd/current/wxagd
scp configs/config.example.yaml user@SERVER:/home/user/.local/share/wxagd/current/config.yaml
scp scripts/wxagd.service user@SERVER:/home/user/.config/systemd/user/wxagd.service
```

然后在服务器上设置权限：

```bash
chmod 755 ~/.local/share/wxagd/current/wxagd
chmod 600 ~/.local/share/wxagd/current/config.yaml ~/.config/systemd/user/wxagd.service
```

安装目录是 `~/.local/share/wxagd/current`，SQLite 数据库和媒体文件放在其中的 `data/`。运行服务不需要仓库源码，仓库只在编译和更新时使用。

### 3. 配置

编辑 `~/.local/share/wxagd/current/config.yaml`（模板见 [configs/config.example.yaml](configs/config.example.yaml)）。至少确认以下项目：

- `runtime.agy.binary_path`：部署用户能执行的 `agy` 绝对路径（例如 `/home/user/.local/bin/agy`）；同时设置 `runtime.agy.default_model`。`runtime.agy.gemini_dir`、`runtime.agy.app_data_dir` 和 `runtime.agy.cwd` 指向所有会话共用的同一份 agy 登录与工作目录；工具权限由管理员 ID 决定，不靠分开登录。
- `webui.listen_addr`：默认 `127.0.0.1:8765`。保持只监听本机，通过 SSH 隧道访问。
- `channels.native.enabled` 与 `channels.native.account_id`：Agent WeChat 已登录时可以启用并填写账号；也可以先保持关闭，首次连接时在控制台启用。`base_url` 默认 `http://127.0.0.1:6174`。
- `admins.native_ids`：管理员本人的微信 ID；`access.dm_whitelist`、`access.group_whitelist` 和 `access.group_mode` 控制哪些私聊和群聊会收到回复。

Native 凭据：当 `channels.native.token` 为空且 `base_url` 是 `http://127.0.0.1:6174` 时，wxagd 会读取部署用户的 `<data dir>/api-token`：设置了 `$AGENT_WECHAT_DATA_DIR` 就用 `$AGENT_WECHAT_DATA_DIR/api-token`，否则用 `$XDG_DATA_HOME/agent-wechat/api-token`（默认 `~/.local/share/agent-wechat/api-token`）。如果 Agent WeChat 使用了自定义数据目录或 token 位置（例如容器把 token 挂载到了别处），可以把 token 填到 `channels.native.token`，或者在用户服务单元里加一行环境变量：

```ini
[Service]
Environment="AGENT_WECHAT_DATA_DIR=/absolute/path/to/agent-wechat-data"
```

这个目录里需要有名为 `api-token` 的文件；如果 token 文件叫别的名字或放在别处，请改用 `channels.native.token`。配置文件和单元文件只应让部署用户可读。

### 4. 校验并启动

在服务器上以部署用户执行：

```bash
cd ~/.local/share/wxagd/current
./wxagd -version
./wxagd -check-config -config config.yaml
loginctl enable-linger "$USER"   # 可能需要 sudo；让用户服务随系统启动
systemctl --user daemon-reload
systemctl --user enable --now wxagd.service
systemctl --user status wxagd.service --no-pager
journalctl --user -u wxagd.service -n 50 --no-pager
```

看到 `config OK` 后再启动服务。服务默认监听 `127.0.0.1:8765`（WebUI）和 `127.0.0.1:8766`（MCP）。在本机检查控制台：`curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8765/` 应输出 `200`。之后按[首次使用](#首次使用)登录 agy、接入微信并设置管理员。

### 5. 更新与回滚

有新版本时重新编译，只替换二进制，保留 `config.yaml` 和 `data/`：

```bash
systemctl --user stop wxagd.service
cp ~/.local/share/wxagd/current/wxagd ~/.local/share/wxagd/current/wxagd.previous
# 把新的二进制上传到 ~/.local/share/wxagd/current/wxagd
cd ~/.local/share/wxagd/current && ./wxagd -check-config -config config.yaml
systemctl --user start wxagd.service
systemctl --user is-active wxagd.service
```

如果启动或健康检查失败，用 `wxagd.previous` 恢复后重新启动。升级前请备份 `current/`（至少 `current/data` 和 `config.yaml`）。如果服务器上有仓库源码，也可以直接运行 `./update.sh`，它会自动编译、备份、执行启动检查并在失败时回滚。

### 无桌面环境的 agy 登录注意

所有会话共用同一个 agy 账号与 app-data 目录（见[首次使用](#首次使用)），只需登录一次。`agy` 检测到 SSH 会话时会把 token 存在文件里；systemd 用户服务既没有 SSH 会话，也没有桌面 keyring。登录后请确认 `runtime.agy.app_data_dir` 配置的 app-data 目录里有当前格式的 `antigravity-oauth-token`。如果只在服务里出现模型刷新或额度显示“未登录”，而 SSH 里 `agy models` 正常，请重新执行登录命令。

## 首次使用

1. **登录 agy。** 所有会话共用同一个 agy 账号与 app-data 目录，登录一次即可：

   ```bash
   agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
   ```

2. **打开控制台** [http://127.0.0.1:8765](http://127.0.0.1:8765)。如果 Linux 服务器在远端，请在自己的电脑上执行下面的命令，将用户名和服务器地址换成实际值，并保持终端开启。

   ```bash
   ssh -N -L 8765:127.0.0.1:8765 user@SERVER_IP
   ```

3. **设置助手。** 使用 `admin` / `wx123456` 登录，在 **Agent 设置 → 管理员** 中修改密码并填入你本人的微信 ID。请勿将控制台直接暴露在公网。在 **模型与服务** 中选择当前账号可用的模型和推理档位，再到 **回复范围** 将回复限制到测试会话。
4. **在总览接入微信。** 如果其他机器人正在轮询同一账号，请先停止轮询。

   - **Native** 会检测本机 `http://127.0.0.1:6174` 上的 Agent WeChat 服务并复用本机授权。使用 Linux 默认安装方式时，无需手填 API 密钥。已登录时直接核对识别出的账号。未登录时点击 **扫码登录** 或 **创建账号并扫码**，在手机微信上确认。有多个账号时，选择要使用的账号。点击 **启用渠道** 后才会开始收发消息。
   - **Weixin OC** 是可选的管理员私聊渠道，扫描它自己的二维码即可绑定账号。

5. **发送 `/help`** 检查收发是否正常。群聊中仅限管理员先 @ 助手再发送指令。再问一个问题，确认 AI 能正常回复。**接入后会真实发送微信消息。** 管理员能以服务账号的权限执行服务器命令，只应授权可信的微信 ID。群内回复对所有群成员可见。

## Native 微信掉线邮件

进入 **Agent 设置 → 通知中心**，先保持提醒关闭。选择 SMTP（SSL/TLS 或 STARTTLS，使用 PLAIN 认证）或 [Resend API](https://resend.com/docs/api-reference/emails/send-email)，填写发件信息和收件邮箱，多个地址用逗号分隔。收件人能看到彼此的地址。可选填控制台地址，在邮件中附上登录链接。保存更改，点击「发送测试邮件」，确认收件后再开启提醒并保存。切换方式会保留两套配置，密钥留空保留原值。请保护好含密钥的配置文件及备份。

只检查已启用的 Native 渠道，WeixinOC 不触发邮件。约每 10 秒检查一次，明确需要重新登录时立即提醒，普通断线默认持续 3 分钟后提醒。重复间隔为 0 时每次掉线只发一次，恢复邮件默认开启。停用渠道或停止服务不发告警，重启后重新计时。服务停止或服务器无法访问邮件服务时，内置通知无法送达。

## 常用指令

下表列出私聊权限。群聊中的内置指令和自定义快捷指令仅限管理员使用，须直接 @ 助手后输入指令，例如 `@助手 /help`。其他群聊指令会被静默忽略。

| 指令 | 用途 | 谁能用 |
| --- | --- | --- |
| `/help` | 查看可用指令 | 已准入用户 |
| `/reset` | 在当前聊天中重新开始对话 | 已准入用户 |
| `/forget <ID>` | 删除本人指定的记忆及同来源记录 | 已准入用户 |
| `/status` | 查看服务和渠道状态 | 管理员 |
| `/pause` | 暂停自动回复 | 管理员 |
| `/resume` | 恢复自动回复 | 管理员 |

## 日常维护

请使用安装时的 Linux 账号，在克隆的仓库目录中运行脚本。

| 操作 | 命令 |
| --- | --- |
| 查看状态 | `systemctl --user status wxagd` |
| 重启服务 | `systemctl --user restart wxagd` |
| 实时查看日志 | `journalctl --user -u wxagd -f` |
| 更新到 main 最新版本 | `./update.sh` |
| 卸载并保留数据 | `./uninstall.sh` |
| 确认后删除安装目录中的程序、数据和更新备份 | `./uninstall.sh --purge` |

更新脚本先编译并检查配置，再停服备份。上一版程序和数据保存在 `~/.local/share/wxagd/previous/current`。如果新服务未通过启动检查，脚本会自动恢复上一版。放在 `current` 以外的数据请单独备份。卸载会保留源码、个人 agy 登录目录和用户的 linger 设置。
