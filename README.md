# WeChat Agent Daemon

English | [Simplified Chinese](README.zh-CN.md)

Run an AI assistant for WeChat on your own Linux machine. It can answer questions in private chats and groups, remember preferences and send scheduled reminders. A built-in web console lets you choose who gets replies, review memories and pause the assistant.

The daemon uses Antigravity CLI (`agy`) for conversations. It stores chat history, memories and tasks locally in SQLite. Prompts and relevant context go to the configured AI service. Optional speech and embedding services also receive the content they process.

## Requirements

WeChat Agent Daemon is a downstream project built on [Agent WeChat](https://github.com/thisnick/agent-wechat). Agent WeChat connects to WeChat and handles messages. This project adds AI replies, memory, scheduling and a web console.

Install both tools yourself before running the installer. Use the same regular Linux account for all three services.

- **Antigravity CLI** (`agy`) runs the AI assistant. Make sure `agy` is on your PATH.
- **Agent WeChat** (`wx`) provides the Native connection for friends and groups. Follow the [Linux installation guide](https://thisnick.github.io/agent-wechat/start/install/). If the daemon is already running, keep it running. Otherwise, start it with `wx daemon install`.

You also need Git, Go 1.27.4 or later, `flock` and a systemd user session.

## Install on Linux

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

The installer builds the app, creates a [configuration](configs/config.example.yaml) and starts a user service. It enables lingering so the service starts at boot and keeps running after logout. Both WeChat connections start disabled.

## First connection

1. **Sign in to agy.** Administrator DMs and public chats use separate login directories. Run the following for each directory that needs a login. You can use the same account for both.

   ```bash
   agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
   agy acp --gemini-dir "$HOME/.local/share/wxagd/current/data/agy-public-gemini" --app-data-dir wxagd-public --login
   ```

2. **Open the console** at [http://127.0.0.1:8765](http://127.0.0.1:8765). For a remote Linux server, run this command on your computer with your own username and server address. Keep the terminal open.

   ```bash
   ssh -N -L 8765:127.0.0.1:8765 user@SERVER_IP
   ```

3. **Set up the assistant.** Sign in with `admin` / `wx123456`. Under **Agent Settings > Administrator**, change the password and add your WeChat ID. Keep the console off the public internet. Choose an available model and reasoning level under **Models and Services**. Limit replies to a test chat under **Reply Scope**.
4. **Connect WeChat** from **Overview**. Stop any other bot polling the same account before enabling replies.

   - **Native** detects the local Agent WeChat service at `http://127.0.0.1:6174` and reuses its local credentials. With the default Linux setup, you do not need to enter an API key. If already signed in, check the detected account. Otherwise, choose **Scan to sign in** or **Create account and scan** and confirm on your phone. If several accounts are available, select the one you want. Click **Enable channel** to start receiving and replying to messages.
   - **Weixin OC** is an optional channel for private messages with the administrator. Scan its separate QR code to link your account.

5. **Send `/help`** in an allowed chat. In groups, mention the assistant first. Try a question next to check the AI connection. **Connected channels send real messages.** Only grant administrator access to trusted IDs. They can run server commands as the service user, and group replies are visible to everyone in the group.

## Chat commands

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
