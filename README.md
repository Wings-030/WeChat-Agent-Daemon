# WeChat Agent Daemon

English · [Simplified Chinese](README.zh-CN.md)

Run a WeChat AI assistant on your own Linux server. It can reply to friends and groups, remember preferences and send scheduled reminders. Manage everyday settings from a web console.

This project builds on [Agent WeChat](https://github.com/thisnick/agent-wechat) for WeChat messaging and uses Antigravity CLI (`agy`) to generate replies.

[Local preview](#local-preview) · [Quick start](#quick-start) · [First connection](#first-connection) · [Chat commands](#chat-commands) · [Updates and removal](#updates-and-removal) · [Troubleshooting and backups](#troubleshooting-and-backups)

The console follows your browser language on first use. Choose English or Simplified Chinese on the sign-in page or in the navigation panel. Your browser remembers the selection. Save edits before switching languages.

## Features

| Feature | Description |
| --- | --- |
| WeChat sign-in | Reuse an existing Agent WeChat login or scan a QR code in the console. Choose which account to use. |
| Group replies | Choose whether to quote the message, @ the sender or reply directly, globally or per group. After a pat, the assistant always replies without quoting or mentioning anyone and can pat back. |
| Private and group chats | Choose which friends and groups get replies. Group members can wake the assistant with a mention, a wake phrase or a WeChat pat directed at it. Pats between other members never trigger replies. Optional random replies are available. |
| Administrator access | The assistant checks the sender’s WeChat ID on every turn. Administrators can manage the server in allowed groups. Other members get a limited set of tools. |
| Personality and models | Set the tone, choose a model and reasoning level available in `agy`, or select different models for individual chats. Under Prompt Management, inspect built-in templates, context formats and MCP tool descriptions. |
| Chat commands | Use six built-in commands or add shortcuts for common replies, such as `/hours` for opening times. |
| Long-term memory | Search, inspect and export memories. Open the star map in full screen, select a person to focus or zoom in to see memory labels. Correct or forget records you can manage. Group chats retrieve only memories allowed for that audience. |
| Messages and reminders | Review and edit drafts before sending. Schedule a one-time reminder or a recurring one, such as a meeting reminder every Monday at 9 a.m. server time. Each scheduled run uses a fresh AI session with the task owner’s current tool permissions. The recipient determines the default chat and memory context. Administrator tasks can explicitly read other chats. The assistant can follow up on recent reports sent to the chat without loading the task’s intermediate steps. |
| WeChat management | Manage contacts, friend requests, labels and stickers, and review previous actions. |
| Voice messages | Let `agy` listen to incoming voice messages directly. Add a text-to-speech service for spoken replies. |
| Monitoring and backups | Check message history, connection status and remaining AI quota. Pause replies, schedule backups and get email alerts when WeChat goes offline. |
| Service maintenance | Install, update and uninstall with scripts. Updates back up the installation and attempt to restore it if the new service fails its startup check. |

In **WeChat management → Stickers**, filter Saved by Joy, Affection, Sadness, Anger, Surprise, Silliness, Everyday or Other. Assign categories individually or in batches. Usage preferences can restrict categories globally or per chat. Test semantic search to inspect ranked results without sending a message. The query goes to the configured embedding service when an index is available. Scores measure ranking, not probability.

Use **Auto-save → Analyze all** to fill gaps, including outdated vectors. **Reanalyze all** sends images to agy again and may incur charges. New manual edits are preserved. Older annotations lack edit history and may be replaced. Unknown legacy categories appear as Other. Send totals start with retained delivery records.

After 30 minutes of inactivity, background learning processes remaining complete private exchanges and eligible group messages in separate batches per chat. Set `pipeline.idle_review` to `0s` to disable idle review. Independently, at 04:00 server local time the daemon processes outstanding batches, flags directly opposing preferences and archives eligible duplicates. A missed run starts when available later that day.

### Data storage and privacy

Chat history, memories and tasks are stored in SQLite on your server. The AI service receives prompts and relevant context. Optional speech and embedding providers receive the content they process.

## Local preview

Preview the console with sample data without installing `wx` or `agy`. With Go 1.27.4 or later, run this from the repository root.

```bash
go run ./cmd/wxagd -preview
```

Open [http://127.0.0.1:8765](http://127.0.0.1:8765) and sign in with `admin` / `wx123456`.

If port 8765 is in use, append `-preview-addr 127.0.0.1:8766` to the command and open [http://127.0.0.1:8766](http://127.0.0.1:8766).

Press **Ctrl+C** to stop. Each run starts with fresh sample data.

## Quick start

Follow these steps on a Linux server with Go installed. If your server lacks Go, use the [manual deployment guide](docs/deployment.md) to build on another computer and upload the program.

### 1. Prepare the server

Use the same regular Linux account for installation and sign-in. You need systemd user services, Git, Go 1.27.4 or later, `flock` and Antigravity CLI. Make sure you can run `agy` in your terminal.

For WeChat friends and groups, install `wx` using the [Agent WeChat installation guide](https://thisnick.github.io/agent-wechat/start/install/). On first use, run `wx daemon install`. Skip this if the daemon is already running.

### 2. Sign in to the AI service

Run this on the server. All chats share one `agy` account. **Skip this step if the same Linux user is already signed in with the default directories.**

```bash
agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
```

### 3. Install and start the assistant

Run these commands on the server without `sudo`.

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

Look for `wxagd running` to confirm the startup check passed. The installer builds the app, creates the configuration and sets up a service that starts at boot. Both WeChat channels start disabled on a fresh install.

### 4. Open the console

For a remote server, run this on **your own computer**. Replace `user` and `SERVER` with your server username and address. Keep the terminal open while using the console.

```bash
ssh -N -L 8765:127.0.0.1:8765 user@SERVER
```

Open [http://127.0.0.1:8765](http://127.0.0.1:8765) and sign in with `admin` / `wx123456`. If your browser runs on the server, open the link directly. Keep the console off the public internet.

## First connection

1. **Change the console password.** Go to Agent Settings → Administrator. Sign back in on all devices with the new password. Your `agy` login stays active.
2. **Choose a WeChat administrator.** On the same page, enter the WeChat ID you will send commands from. Only add trusted IDs. Administrators can run server commands with the Linux service user’s permissions.
3. **Choose a model and who gets replies.** Refresh the list under Models and Services and pick an available model. Under Reply Scope, start with administrators only and group replies off. Save your settings. By default, once WeChat is connected, anyone in any group the account belongs to can wake the assistant with a mention.
4. **Connect WeChat.** Under Overview → Friends and Groups, select a signed-in account or scan the QR code and confirm on your phone. Stop any other client polling that account, then click Enable Channel. The assistant can now send real messages.
5. **Send two test messages.** From the administrator account, send `/help` in a private chat to test WeChat delivery. Then say “Hello” to test the AI. Once both work, allow other friends or selected groups as needed.

For administrator-only private messages, you can also use **Weixin OC**. Scan its separate QR code to link the administrator and enable the channel. Skip this if you only use Native.

## Link your Native and OC memories

After sending a direct message from each administrator account, pause automatic replies and open **Memory Center**. Expand **Identity details** to verify the accounts, then link them and resume replies. Existing verified pairs work after updating without relinking.

Both direct chats can recall earlier personal memories. New facts belong to the pair. Corrections follow the original fact. Unlinking restores separate access and suspends shared facts until the same pair is linked again. Linking and unlinking clear related session context and pending learning samples. Group chats still exclude private memories.

## Usage

Filter **Usage** by server date, model, purpose, channel, account, chat, scheduled task or session type. Select a ranking entry to narrow the results. Select a turn timestamp to inspect its response steps and trace ID. The annual heatmap has its own year selector. Turn timestamps use browser time. CSV exports include retained turns matching the filters.

One turn can include several model responses. The ACP total takes precedence, including when transcript counts disagree. Steps provide a cross-check and can supply a derived total when no upstream total is available. The two sources never add together. A dash means unavailable. Columns sum available values only. Coverage is the fraction of turns with totals. Cache hit rate requires complete, separable input and cache counters. Token volume does not predict subscription quota or billing.

Adjust collection and retention in the model settings under **Agent settings** or edit `usage` in the [example configuration](configs/config.example.yaml). Defaults are 90 days of turns and 30 days of steps. Expired turns roll up into retained daily summaries using server dates. Shortening retention removes expired details at cleanup. Turn off `step_details` to stop reading step logs. Turning off `enabled` pauses persistence and pruning. Existing history and the live overview remain available.

Tracking starts when enabled. It does not import entire prior conversations. The `/reset` command keeps usage records. Only new log data from managed sessions is read. Statistics store counters, models, timestamps, status and identifiers for accounts, chats, tasks and sessions. Message text, prompts and tool arguments are excluded. Protect databases, backups and CSV files. Missing or delayed logs, crashes and a full write queue can leave gaps.

## Chat commands

Native checks the speaker’s WeChat ID on every turn. Administrators can target another chat from a DM or an allowed group. Specify the recipient for pats, voice, videos, albums, contact cards, shared links, group notes, stickers and group history. The destination’s sticker settings and voice limits apply.

In Native DMs and groups, the assistant decides whether to pat back when someone pats it. A pat needs an eligible message from the person being patted. If the pat fails, the assistant can still reply in text. When reviewing group messages, administrators can see recent pat-back results where available (up to 100 per group in 24 hours). An unknown result is never retried automatically.

The table lists private chat permissions. **Only administrators can use commands in groups**, and they must mention the assistant directly first, for example `@Assistant /help`. This also applies to custom shortcuts. Everyone in the group can see replies.

| Command | Action | Who can use it in a private chat |
| --- | --- | --- |
| `/help` | List your available commands | Allowed users |
| `/reset` | Restart the current conversation and keep long-term memories | Allowed users |
| `/forget <ID>` | Forget one of your memories and related records from the same source | Allowed users |
| `/status` | Check service and channel health | Administrators |
| `/pause` | Pause automatic replies | Administrators |
| `/resume` | Resume automatic replies | Administrators |

## Updates and removal

Run the scripts from the cloned repository as the user who installed the service. For manual installs, follow [Manual updates and rollback](docs/deployment.md#manual-updates-and-rollback).

| Task | Command |
| --- | --- |
| Check status | `systemctl --user status wxagd` |
| Diagnose failures | Activity → Error logs. Filter by time, feature, model or category. Match the call ID under technical details. Hourly cleanup retains up to 10,000 entries from the last 30 days. |
| Follow logs | `journalctl --user -u wxagd -f` |
| Restart | `systemctl --user restart wxagd` |
| Update from a clean `main` branch with no uncommitted changes | `./update.sh` |
| Uninstall and keep configuration, data and backups | `./uninstall.sh` |
| Also delete the installed configuration, data and update backups after confirmation | `./uninstall.sh --purge` |

## Troubleshooting and backups

### `/help` works but the AI does not reply

Built-in commands run locally. Check that replies are active and refresh the model list under Models and Services. If that fails, run `agy models` on the server as the installation user and see [Sign-in troubleshooting](docs/deployment.md#sign-in-troubleshooting).

The overview shows which allowance ran out. Calls to the selected model’s pool resume after a quota check confirms that both the five-hour and weekly windows have capacity. If both are exhausted, the assistant checks at the later reset. It never switches models or replays skipped messages.

Select **Refresh quota** to check again now or **Release this hold** to allow calls immediately. If the provider rejects another call, the assistant may pause calls again.

**Automatic quota protection** is on by default. To change it, go to **Agent Settings → Models and Services**, toggle the setting and save your changes.

### WeChat account missing from the console

Check that Agent WeChat is running under the same Linux account. The default setup reads its credentials automatically. For custom directories, see [Native connection settings](docs/deployment.md#native-connection-settings).

### Backups and storage locations

Open Data and Backups to create a snapshot or enable automatic backups. The default installation is in `~/.local/share/wxagd/current`, with settings in `config.yaml`, databases and media in `data/`, and snapshots in `data/backups/`.

<details>
<summary>Enable email alerts when WeChat goes offline</summary>

Under Agent Settings → Notifications, choose SMTP or [Resend](https://resend.com/docs/api-reference/emails/send-email). Enter sender details and comma-separated recipients. Recipients can see each other’s addresses. Save and send a test email. After it arrives, enable alerts and save again.

Only the enabled Native channel is monitored. An explicit request to sign in again triggers an immediate alert. Other outages trigger an alert after three minutes by default. Recovery email is on by default. A repeat interval of zero sends one alert per outage. A stopped service cannot send alerts, and restarting resets the timer.

</details>

[Manual deployment and advanced settings](docs/deployment.md) · [Configuration template](configs/config.example.yaml) · [Protocols (Chinese)](docs/contracts.md) · [Memory design (Chinese)](docs/memory-architecture.md)
