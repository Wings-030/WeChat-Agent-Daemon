# 手动部署与升级

[返回首页](../README.zh-CN.md) · [English](deployment.md)

- **第一次安装，服务器有 Go**：用首页的[快速安装](../README.zh-CN.md#快速安装)即可。
- **服务器没有 Go**：直接从 [GitHub Releases](https://github.com/Wings-030/WeChat-Agent-Daemon/releases) 下载预编译的 Linux（`amd64` / `arm64`）压缩包，或按下面的步骤在其他电脑上编译后上传到服务器。
- **已经安装**：脚本安装用 [`./update.sh`](../README.zh-CN.md#运维与故障排查)，手动安装用[手动更新与回滚](#手动更新与回滚)。

## 手动部署

示例适用于 x86-64 Linux 服务器。用同一个普通 Linux 用户运行 `agy`、Agent WeChat 和本服务。先完成首页的[环境准备和 AI 登录](../README.zh-CN.md#1-准备服务器)，手动部署的服务器需要 systemd 用户服务和相应的运行工具。Git 和 Go 只在编译机上使用。

### 1. 获取 Linux 程序包

你可以直接从 [GitHub Releases](https://github.com/Wings-030/WeChat-Agent-Daemon/releases) 下载预编译归档，或在编译机上自行编译。

**方式 A：从 GitHub Releases 下载预编译包（服务器无 Go 时推荐）**

下载对应架构的 `wxagd_<version>_linux_amd64.tar.gz`（或 `arm64`）和 `checksums.txt` 到服务器，校验后解压到 `$HOME/wxagd-upload`：

```bash
mkdir -m 700 "$HOME/wxagd-upload"
# 将压缩包与 checksums.txt 下载到 "$HOME/wxagd-upload" 后执行：
cd "$HOME/wxagd-upload"
sha256sum -c checksums.txt --ignore-missing
tar -xzf wxagd_*_linux_*.tar.gz --strip-components=1
```

每个 Release 压缩包内已包含 `wxagd`、`config.example.yaml`、`wxagd.service` 和 `LICENSE`。使用方式 A 时可跳过第 2 步，在第 3 步中将 `install -m 755 wxagd-linux-amd64 "$live/wxagd"` 改为 `install -m 755 wxagd "$live/wxagd"` 即可。

**方式 B：在编译机上从源码生成程序**

使用 Go 1.27.4 或更高版本。在仓库根目录根据你的系统选择一组命令。

**Windows PowerShell**（[构建脚本](../scripts/build-linux.ps1)会打印 SHA-256）

```powershell
./scripts/build-linux.ps1
```

**Linux 或 macOS**

```bash
mkdir -p dist
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.commit=$(git rev-parse --short HEAD)" \
  -o dist/wxagd-linux-amd64 ./cmd/wxagd
if command -v sha256sum >/dev/null; then
  sha256sum dist/wxagd-linux-amd64
else
  shasum -a 256 dist/wxagd-linux-amd64
fi
```

### 2. 上传三个文件

在服务器上准备一个空的临时目录。如果目录已存在，先确认其中没有要保留的同名文件。后续命令假定你使用默认的安装路径。

```bash
mkdir -m 700 "$HOME/wxagd-upload"
```

回到编译机，在仓库根目录执行一次上传。把 `user@SERVER` 换成你的服务器用户名和地址。

```bash
scp dist/wxagd-linux-amd64 configs/config.example.yaml scripts/wxagd.service user@SERVER:wxagd-upload/
```

在服务器上运行 `sha256sum ~/wxagd-upload/wxagd-linux-amd64`，确认结果与编译机上的 SHA-256 一致再继续。

### 3. 安装并配置

以下命令只用于首次安装。在服务器的 Bash 终端执行。若已有安装目录或服务文件，先核对现有安装，不要覆盖已有配置。

```bash
(
  set -eu
  umask 077
  cd "$HOME/wxagd-upload"
  live="$HOME/.local/share/wxagd/current"
  unit="$HOME/.config/systemd/user/wxagd.service"
  test ! -e "$live" && test ! -e "$unit" || exit 1
  mkdir -p "$live/data" "$(dirname "$unit")"
  install -m 755 wxagd-linux-amd64 "$live/wxagd"
  install -m 600 config.example.yaml "$live/config.yaml"
  install -m 600 wxagd.service "$unit"
)
```

运行 `command -v agy` 和 `echo "$HOME"` 查看实际路径。打开 `~/.local/share/wxagd/current/config.yaml`，在已有的 `runtime.agy` 下修改以下字段。下例假设用户目录是 `/home/alice`，请换成实际绝对路径。不要把 `$HOME` 或 `~` 原样写入 YAML。

```yaml
runtime:
  agy:
    binary_path: /home/alice/.local/bin/agy
    gemini_dir: /home/alice/.gemini
    app_data_dir: antigravity-cli
    cwd: /home/alice
    image_output_allowlist:
      - /home/alice/.gemini/antigravity-cli/brain
```

保留[模板](../configs/config.example.yaml)中的其他设置。首次安装先让两个微信渠道保持关闭。默认控制台和 MCP 只监听本机的 `127.0.0.1:8765` 和 `127.0.0.1:8766`。

### 4. 检查并启动

```bash
cd ~/.local/share/wxagd/current
./wxagd -check-config -config config.yaml
```

看到 `config OK` 后再启动。配置检查只验证文件格式和设置，AI 登录及微信连接要在控制台确认。

```bash
loginctl enable-linger "$(id -un)"
systemctl --user daemon-reload
systemctl --user enable --now wxagd.service
systemctl --user status wxagd.service --no-pager
```

如果启用 linger 时权限不足，请管理员为该用户开启，以便退出 SSH 后服务继续运行。看到 `active (running)` 后，回到首页[打开控制台](../README.zh-CN.md#4-打开控制台)并完成首次设置。

## 升级前备份

手动更新时请先备份。先确认磁盘空间充足，以下命令会停服，并复制默认安装目录和服务文件。记下打印出的备份路径。安装目录外的数据库和文件需要单独备份。

```bash
(
  set -eu
  root="$HOME/.local/share/wxagd"
  backup=$(mktemp -d "$root/backup.XXXXXXXX")
  printf '%s\n' "$backup"
  systemctl --user stop wxagd.service
  cp -a "$root/current" "$backup/current"
  cp -p "$HOME/.config/systemd/user/wxagd.service" "$backup/wxagd.service"
)
```

备份包含密钥和聊天数据，请妥善保管。备份失败时先处理错误，不要继续替换文件。

## 手动更新与回滚

手动部署没有安装脚本的管理标记，不能直接使用 `./update.sh` 或 `./uninstall.sh`。

1. 重新编译。在编译机运行 `scp dist/wxagd-linux-amd64 user@SERVER:wxagd-upload/`，核对文件校验值。只上传新程序。
2. 按[升级前备份](#升级前备份)停服并备份。
3. 在服务器上执行以下命令。新程序先检查现有配置，检查通过才替换旧程序。

```bash
(
  set -eu
  cd "$HOME/.local/share/wxagd/current"
  install -m 755 "$HOME/wxagd-upload/wxagd-linux-amd64" wxagd.new
  ./wxagd.new -check-config -config config.yaml
  mv wxagd.new wxagd
  systemctl --user start wxagd.service
  systemctl --user status wxagd.service --no-pager
)
```

**回滚**：启动失败时，先用 `journalctl --user -u wxagd -n 50 --no-pager` 查看原因。需要恢复时，停止服务，将当前的 `current` 目录改名保留，从刚才的备份复制整份 `current` 到原位置，并将备份中的 `wxagd.service` 放回 `~/.config/systemd/user/`。执行 `systemctl --user daemon-reload` 和 `systemctl --user start wxagd`。恢复旧数据库会回退聊天记录和任务状态，重新启用前请核对已发送的提醒。

## 登录排查

用安装时的 Linux 用户执行 `agy models` 和 `agy usage --json`，检查模型列表和额度。控制台查询这两项时使用 CLI 的默认登录，对话则使用 `runtime.agy` 配置的目录。两者结果不一致时，先核对运行用户、`binary_path`、`gemini_dir` 和 `app_data_dir`。

默认环境需要重新授权时，执行首页的[登录命令](../README.zh-CN.md#2-登录-ai-账号)。自定义目录时，将命令中的两个目录参数换成配置中的值。管理员和普通用户共用这次登录。

## Native 连接设置

默认地址为 `http://127.0.0.1:6174`。保持 `channels.native.token` 为空时，服务会读取 Agent WeChat 数据目录中的 `api-token`。优先使用 `AGENT_WECHAT_DATA_DIR`，其次是 `$XDG_DATA_HOME/agent-wechat`，通常为 `~/.local/share/agent-wechat`。

自定义目录时，执行 `systemctl --user edit wxagd.service`，添加以下内容并替换路径。这样脚本更新服务文件时仍可保留你的设置。

```ini
[Service]
Environment="AGENT_WECHAT_DATA_DIR=/absolute/path/to/agent-wechat-data"
```

保存后运行 `systemctl --user restart wxagd`。如果令牌文件名不同或使用其他网关地址，请填写 `channels.native.token`，并确保配置文件仅部署用户可读写。

## 可选服务与维护

- **语音合成和向量服务**：在控制台更换协议、主机或端口时需重填 API Key。仅调整模型或路径时可以留空保留原密钥。
- **邮件**：SMTP 支持 TLS 和 STARTTLS，使用 PLAIN 认证。更换 SMTP 主机需重新输入授权码。切换 SMTP 和 Resend 时保留两套配置。
- **脚本安装**：普通更新将上一版保存在 `~/.local/share/wxagd/previous/current`。卸载不会删除源码、个人 `agy` 登录目录或关闭用户的 linger 设置。
