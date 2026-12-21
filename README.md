# WeChat Agent Daemon

English | [Simplified Chinese](README.zh-CN.md)

WeChat Agent Daemon is a self-hosted AI assistant for WeChat on Linux. It is a downstream project built on [Agent WeChat](https://github.com/thisnick/agent-wechat), which connects to WeChat and handles messages. This project uses Antigravity CLI (`agy`) to generate replies and provides a web console for managing the assistant.

## Features

| Feature | What you can do |
| --- | --- |
| WeChat sign-in | Reuse a local Agent WeChat login or scan a QR code in the console. Select an account and enable replies without editing a configuration file. |
| Chat replies | Choose which friends and groups get replies. In groups, the assistant can wait for a mention or a wake phrase, or occasionally join the conversation on its own. |
| Group permissions | In allowed Native groups, the assistant checks the sender's WeChat ID on each turn. The administrator ID keeps full tools in every chat; other members stay on the restricted public tier. |
| Assistant settings | Set the tone of replies, choose a model and reasoning level offered by `agy`, and add shortcuts for common answers. |
| Chat commands | View all six built-in commands and your custom shortcuts in the console. Send `/help` in WeChat to see which commands you can use. |
| Long-term memory | Search saved facts, explore connections in the interactive memory graph, and correct, forget or export memories. Group replies use only memories the group may see. |
| Messages and reminders | Preview and edit a draft before sending it. Schedule a one-time reminder or set it to repeat, for example every Monday at 9 a.m. server time. |
| WeChat management | Use the Native channel to manage contacts, friend requests, labels and stickers, and review past actions. |
| Voice messages and replies | Incoming voice is passed directly to `agy` as audio, and optional TTS can send spoken replies. |
| Linux service management | Install, update or uninstall the service with the included scripts. If an update fails its startup check, the previous installation is restored automatically. |
| Service monitoring | Check channel status and remaining AI quota, review message history, pause automatic replies and schedule backups. |

**Data and privacy.** Chat history, memories and tasks are stored locally in SQLite. The AI service receives prompts and relevant context. Optional text-to-speech and embedding services receive the content they process.

When changing the TTS or embedding endpoint in the console, enter a new API key if the scheme, host or port changes. A path-only change keeps the saved key.

## Requirements

Install both tools yourself before running the installer. Use the same regular Linux account for all three services.

- **Antigravity CLI** (`agy`) runs the AI assistant. Make sure `agy` is on your PATH.
- **Agent WeChat** (`wx`) provides the Native connection for friends and groups. Follow the [Linux installation guide](https://thisnick.github.io/agent-wechat/start/install/). If the daemon is already running, keep it running. Otherwise, start it with `wx daemon install`.

You also need Git, Go 1.27.4 or later (only on the machine that builds), `flock` and a systemd user session.

## Install on Linux

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

The installer builds the app, creates a [configuration](configs/config.example.yaml) and starts a user service. It enables lingering so the service starts at boot and keeps running after logout. Both WeChat connections start disabled.

If the server has no Go toolchain, or you prefer to build on another machine, use [Deploy a prebuilt binary](#deploy-a-prebuilt-binary) instead.

## Deploy a prebuilt binary

Use this route when the server has no Go toolchain or you want to build once and copy the result. The examples assume an x86-64 Linux server and a regular deployment user; replace `user@SERVER` and `/home/user` with your own values.

### 1. Build the binary

On a machine with Go 1.27.4 or later, run this from the repository root:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -ldflags "-s -w -X main.version=prebuilt -X main.commit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +%FT%TZ)" \
  -o dist/wxagd-linux-amd64 ./cmd/wxagd
```

On Windows PowerShell, the included script sets the target platform and build metadata for you:

```powershell
./scripts/build-linux.ps1 -Output dist/wxagd-linux-amd64
```

The result is a static binary with CGO disabled. Record its SHA-256 so you can compare it after upload: `sha256sum dist/wxagd-linux-amd64` (PowerShell: `Get-FileHash dist/wxagd-linux-amd64 -Algorithm SHA256`).

### 2. Upload the files

Create the installation directories on the server:

```bash
ssh user@SERVER 'mkdir -p ~/.local/share/wxagd/current/data ~/.config/systemd/user'
```

Copy the binary, the configuration template and the user unit from the build machine:

```bash
scp dist/wxagd-linux-amd64 user@SERVER:/home/user/.local/share/wxagd/current/wxagd
scp configs/config.example.yaml user@SERVER:/home/user/.local/share/wxagd/current/config.yaml
scp scripts/wxagd.service user@SERVER:/home/user/.config/systemd/user/wxagd.service
```

Then set permissions on the server:

```bash
chmod 755 ~/.local/share/wxagd/current/wxagd
chmod 600 ~/.local/share/wxagd/current/config.yaml ~/.config/systemd/user/wxagd.service
```

The installation lives in `~/.local/share/wxagd/current`; its `data/` directory holds the SQLite databases and media files. Running the service does not need the repository checkout, which is only used for building and updating.

### 3. Configure

Edit `~/.local/share/wxagd/current/config.yaml` (template: [configs/config.example.yaml](configs/config.example.yaml)). Check at least these settings:

- `runtime.agy.binary_path`: the absolute path of `agy` that the deployment user can run (for example `/home/user/.local/bin/agy`); also set `runtime.agy.default_model`. `runtime.agy.gemini_dir`, `runtime.agy.app_data_dir` and `runtime.agy.cwd` point at the single shared agy login and working directory used by every chat. Tool permissions are decided by the administrator ID, not by separate logins.
- `webui.listen_addr`: defaults to `127.0.0.1:8765`. Keep it on loopback and access it through an SSH tunnel.
- `channels.native.enabled` and `channels.native.account_id`: enable and set the account once Agent WeChat is signed in, or leave the channel disabled and enable it from the console during the first connection. `base_url` defaults to `http://127.0.0.1:6174`.
- `admins.native_ids`: the administrator's own WeChat ID; `access.dm_whitelist`, `access.group_whitelist` and `access.group_mode` control which private chats and groups get replies.

Native credentials: when `channels.native.token` is empty and `base_url` is `http://127.0.0.1:6174`, wxagd reads `<data dir>/api-token` for the deployment user: `$AGENT_WECHAT_DATA_DIR/api-token` if set, otherwise `$XDG_DATA_HOME/agent-wechat/api-token` (default `~/.local/share/agent-wechat/api-token`). If Agent WeChat uses a custom data directory or token location (for example a container that mounts the token elsewhere), either put the token in `channels.native.token`, or add an environment line to the user unit:

```ini
[Service]
Environment="AGENT_WECHAT_DATA_DIR=/absolute/path/to/agent-wechat-data"
```

That directory must contain a file named `api-token`. If the token file has another name or lives elsewhere, set `channels.native.token` instead. Keep the configuration file and the unit readable only by the deployment user.

### 4. Validate and start

Run these commands on the server as the deployment user:

```bash
cd ~/.local/share/wxagd/current
./wxagd -version
./wxagd -check-config -config config.yaml
loginctl enable-linger "$USER"   # may require sudo; starts the user manager at boot
systemctl --user daemon-reload
systemctl --user enable --now wxagd.service
systemctl --user status wxagd.service --no-pager
journalctl --user -u wxagd.service -n 50 --no-pager
```

Wait for `config OK` before starting the service. The service listens on `127.0.0.1:8765` (WebUI) and `127.0.0.1:8766` (MCP). Check the console locally: `curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8765/` should print `200`. Then complete [First connection](#first-connection) to sign in to agy, connect WeChat and set the administrator.

### 5. Update and roll back

When a new version is ready, build it again and replace only the binary; keep `config.yaml` and `data/` in place:

```bash
systemctl --user stop wxagd.service
cp ~/.local/share/wxagd/current/wxagd ~/.local/share/wxagd/current/wxagd.previous
# upload the new binary to ~/.local/share/wxagd/current/wxagd
cd ~/.local/share/wxagd/current && ./wxagd -check-config -config config.yaml
systemctl --user start wxagd.service
systemctl --user is-active wxagd.service
```

If startup or the health check fails, restore `wxagd.previous` and start the service again. Back up `current/` (at least `current/data` and `config.yaml`) before changing versions. If the repository is checked out on the server, `./update.sh` performs the build, backup, startup check and automatic rollback for you.

### agy login on a headless server

`agy` stores its token in a file when it detects an SSH session; a systemd user service has neither an SSH session nor a desktop keyring. Every chat shares one agy account and app-data directory (see [First connection](#first-connection)), so only one login is needed. After signing in, make sure the app-data directory configured in `runtime.agy.app_data_dir` contains the current `antigravity-oauth-token` file. If model refresh or quota reports "not logged in" only inside the service while `agy models` works in your SSH shell, run the login command again.

## First connection

1. **Sign in to agy.** Every chat shares one agy account and app-data directory. Sign in once:

   ```bash
   agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
   ```

2. **Open the console** at [http://127.0.0.1:8765](http://127.0.0.1:8765). For a remote Linux server, run this command on your computer with your own username and server address. Keep the terminal open.

   ```bash
   ssh -N -L 8765:127.0.0.1:8765 user@SERVER_IP
   ```

3. **Set up the assistant.** Sign in with `admin` / `wx123456`. Under **Agent Settings > Administrator**, change the password and add your WeChat ID. Keep the console off the public internet. Choose an available model and reasoning level under **Models and Services**. Limit replies to a test chat under **Reply Scope**.
4. **Connect WeChat** from **Overview**. Stop any other bot polling the same account before enabling replies.

   - **Native** detects the local Agent WeChat service at `http://127.0.0.1:6174` and reuses its local credentials. With the default Linux setup, you do not need to enter an API key. If already signed in, check the detected account. Otherwise, choose **Scan to sign in** or **Create account and scan** and confirm on your phone. If several accounts are available, select the one you want. Click **Enable channel** to start receiving and replying to messages.
   - **Weixin OC** is an optional channel for private messages with the administrator. Scan its separate QR code to link your account.

5. **Send `/help`** in an allowed chat. In groups, only the administrator can run commands and must mention the assistant first. Try a question next to check the AI connection. **Connected channels send real messages.** Only grant administrator access to trusted IDs. They can run server commands as the service user, and group replies are visible to everyone in the group.

## Native WeChat email alerts

Open **Agent 设置 → 通知中心** and leave alerts off while setting up delivery. Choose SMTP (implicit TLS or STARTTLS with PLAIN authentication) or the [Resend API](https://resend.com/docs/api-reference/emails/send-email). Enter sender details and comma-separated recipients, who can see each other's addresses. Optionally add the console URL for a sign-in link. Save, click **发送测试邮件**, verify receipt, then enable alerts and save again. Switching providers preserves both configurations. Blank secret fields keep saved values. Protect the configuration file and backups containing these credentials.

The daemon checks the enabled Native channel about every 10 seconds. WeixinOC never triggers email. Login failures requiring reauthentication trigger an alert on detection. Other outages must last 3 minutes by default. A repeat interval of 0 sends one alert per outage. Recovery email is on by default. Disabling Native or stopping the daemon is silent. Restarting resets outage tracking. Delivery requires a running daemon and a reachable mail provider.

## Chat commands

The table lists private chat permissions. In groups, only the administrator can run built-in commands and custom shortcuts. Mention the assistant directly, then type the command (e.g. `@Assistant /help`). Other group commands are ignored.

| Command | Action | Who |
| --- | --- | --- |
| `/help` | List available commands | Allowed users |
| `/reset` | Start a new session in this chat | Allowed users |
| `/forget <ID>` | Remove your memory and related records from the same source | Allowed users |
| `/status` | Check service and channel health | Admin |
| `/pause` | Pause automatic replies | Admin |
| `/resume` | Resume automatic replies | Admin |

## Manage the service

Run scripts from the cloned repository as the installation user.

| Task | Command |
| --- | --- |
| Check status | `systemctl --user status wxagd` |
| Restart | `systemctl --user restart wxagd` |
| Follow logs | `journalctl --user -u wxagd -f` |
| Update from main | `./update.sh` |
| Uninstall and keep data | `./uninstall.sh` |
| Delete the installation and its backups after confirmation | `./uninstall.sh --purge` |

Updates build and check the configuration before stopping the service. The installer keeps the last working installation in `~/.local/share/wxagd/previous/current` and restores it if the new service fails its startup check. Back up any data stored outside `current` separately. Uninstalling leaves your source checkout, personal agy login and user lingering in place.
