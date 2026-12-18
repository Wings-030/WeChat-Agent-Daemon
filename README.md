# WeChat Agent Daemon

English · [简体中文](README.zh-CN.md)

Run an AI assistant for WeChat on your own Linux machine. It can answer questions in private chats and groups, remember preferences and send scheduled reminders. A built-in web console lets you choose who gets replies, review memories and pause the assistant.

The daemon uses Antigravity CLI (`agy`) for conversations. It stores chat history, memories and tasks locally in SQLite. Prompts and relevant context go to the configured AI service. Optional speech and embedding services also receive the content they process.

## Install on Linux

Use a regular account with a systemd user session, Git, Go 1.27.4 or later, `flock` and `agy` on your PATH. For group chats, you also need a running `agent-wechat-native` service. Weixin OC alone supports private messages with the linked administrator.

Run these commands **inside the Linux VM**. You can use Windows just for the browser.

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

2. **Open the console** at [http://127.0.0.1:8765](http://127.0.0.1:8765). From Windows, replace `user@VM_IP` with your Linux username and VM address, then leave this PowerShell window open.

   ```powershell
   ssh -N -L 8765:127.0.0.1:8765 user@VM_IP
   ```

3. **Change the initial password.** Sign in with `admin` / `wx123456`. Go to **Agent 设置 → 管理员** to change your credentials. Keep the console off the public internet. In **模型与服务**, choose a model and reasoning level available to your CLI account.
4. **Choose a connection.** Set the reply scope in **回复范围** before you connect. Start with one test chat. Stop any other bot polling the same account.

   - **Native** supports friends and groups. Set your own WeChat ID under **管理员**. Open `~/.local/share/wxagd/current/config.yaml`. Under `channels.native`, enter the `base_url`, `token` and `account_id` from your Native service, then set `enabled: true`. Restart the service.
   - **Weixin OC** supports administrator DMs only. Scan the Weixin OC QR code on **总览** to link your account.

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
