# WeChat Agent Daemon

[English](README.md) · 简体中文

在自己的 Linux 电脑或虚拟机上运行微信 AI 助手。它可以在私聊和群聊中回答问题、记住偏好、定时发送提醒。你可以在网页控制台设置回复范围、查看和管理记忆，也可以随时暂停自动回复。

助手通过 Antigravity CLI（`agy`）处理对话。聊天记录、记忆和任务保存在本机的 SQLite 数据库中。提问和相关上下文会发送给 AI 服务。启用语音或向量服务后，相应内容也会发送给所选服务商。

## 在 Linux 上安装

使用支持 systemd 用户服务的普通账号，确保能在终端运行 Git、Go 1.27.4 或更高版本、`flock` 和 `agy`。如需群聊，还要单独运行 `agent-wechat-native` 服务。如果只需要管理员本人私聊，可以只用 Weixin OC。

直接在 **Linux 虚拟机里**执行以下命令。Windows 端只需用浏览器访问控制台。

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

安装脚本会编译程序、根据[配置模板](configs/config.example.yaml)生成配置，并启动用户服务。脚本会为当前用户启用 linger，让服务随系统启动，退出终端后也能继续运行。首次安装时两个微信渠道均关闭。

## 首次使用

1. **登录 agy。** 管理员私聊与普通会话使用独立的登录目录。哪个目录还没登录，就执行对应的命令。两边可以用同一个账号。

   ```bash
   agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
   agy acp --gemini-dir "$HOME/.local/share/wxagd/current/data/agy-public-gemini" --app-data-dir wxagd-public --login
   ```

2. **打开控制台** [http://127.0.0.1:8765](http://127.0.0.1:8765)。如果在 Windows 上访问，先将下方的 `user@VM_IP` 换成 Linux 用户名和虚拟机 IP，在 PowerShell 中运行命令并保持窗口开启。

   ```powershell
   ssh -N -L 8765:127.0.0.1:8765 user@VM_IP
   ```

3. **修改初始密码。** 使用 `admin` / `wx123456` 登录，在 **Agent 设置 → 管理员** 中修改账号和密码。请勿将控制台直接暴露在公网。在 **模型与服务** 中选择当前 CLI 账号可用的模型和推理档位。
4. **接入微信。** 先在 **回复范围** 中限制到测试会话，再连接渠道。如果其他机器人正在轮询同一账号，请先停止轮询。

   - **Native** 支持好友私聊和群聊。在 **管理员** 中填入你本人的微信 ID。打开 `~/.local/share/wxagd/current/config.yaml`，在 `channels.native` 下填入 Native 服务的 `base_url`、`token` 和 `account_id`，最后设置 `enabled: true` 并重启服务。
   - **Weixin OC** 只支持管理员本人私聊。在 **总览** 扫描 Weixin OC 二维码即可绑定账号。

5. **发送 `/help`** 检查收发是否正常。群聊中请先 @ 助手。再问一个问题，确认 AI 能正常回复。**接入后会真实发送微信消息。** 管理员能以服务账号的权限执行服务器命令，只应授权可信的微信 ID。群内回复对所有群成员可见。

## 常用指令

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
