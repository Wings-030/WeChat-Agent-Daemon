<p align="center">
  <img src="web/wxagd.svg" alt="WeChat Agent Daemon logo" width="76" height="76" />
</p>

<h1 align="center">WeChat Agent Daemon (wxagd) ✨🐱💜</h1>

<p align="center">
  <strong>English</strong> | <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <em>Give your WeChat a self-hosted AI brain, meow~ 😼 No OpenClaw required!</em><br/>
  A pure-Go personal WeChat AI assistant daemon bridging <a href="https://github.com/thisnick/agent-wechat"><strong>Agent WeChat</strong></a> and <strong>Antigravity CLI (<code>agy</code>)</strong> via ACP &amp; scoped MCP — packed with an interactive star-map memory center, semantic sticker reactions, scheduled reminders, and a twilight-glass web console! (≧▽≦)
</p>

<p align="center">
  <a href="https://github.com/Wings-030/WeChat-Agent-Daemon/releases">Releases</a> ·
  <a href="#try-it-in-30-seconds-local-preview">Local Preview</a> ·
  <a href="#preview">Screenshots</a> ·
  <a href="#highlights">Highlights</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#chat-commands">Commands</a> ·
  <a href="#troubleshooting-and-maintenance">Troubleshooting</a>
</p>

> [!CAUTION]
> **⚠️ Urgent Ban Risk Warning, Meow! Pause the Native (Friends & Groups) Channel — Never Sign In with Real WeChat Accounts! 🐱**
>
> Between **2026-12-27 19:34 and 19:39 (UTC+8)**, the upstream [Agent WeChat (`thisnick/agent-wechat`)](https://github.com/thisnick/agent-wechat/issues/1610) client powering our Native channel was hit by a coordinated cross-version server-side sweep from WeChat (hardcoded protocol fingerprints + ignored anti-cheat probes), causing forced logouts and **72-hour QR desktop-login restrictions** — even one-time logins, zero-message accounts, and custom device names aren't safe! 😾
>
> - **Never sign in to the Native channel with any real or important WeChat account, meow!** If you're already running it, disable the Native channel in the console and stop the `wx` daemon right away — **no auto-reconnecting, repeated QR scans**, or Android emulators during a restriction window! 🐾
> - Just wanna explore the console? Run **[Local Preview](#try-it-in-30-seconds-local-preview)** instead — zero WeChat sign-in, completely risk-free, meow~
> - Only need a personal DM assistant? **Weixin OC** uses a separate protocol and **does not depend on `agent-wechat`**, so it's unaffected by this sweep and safe to enable on its own! ✨

---

## Preview

One pure-Go binary ships a built-in **English & Simplified Chinese** web console (Light, Dark, System, and **Twilight Glass** themes). From QR sign-in and persona tuning to exploring your glowing memory star map, curating stickers, and checking token stats — just point and click in your browser, meow~ 🐾

<p align="center">
  <img src="docs/previews/overview-en.webp" alt="WeChat Agent Daemon Overview — Twilight Glass Theme" width="880" />
</p>

| Interactive Memory Star Map ✨ | Semantic Sticker Library 🐱 | Token & Usage Analytics 📊 |
| :---: | :---: | :---: |
| ![Memory Star Map](docs/previews/memory-en.webp) | ![Sticker Library](docs/previews/stickers-en.webp) | ![Usage Analytics](docs/previews/usage-en.webp) |

> **Curious what it feels like before deploying?** Jump straight to [Local Preview](#try-it-in-30-seconds-local-preview), meow~ (ฅ'ω'ฅ) One `go run` command boots a full interactive sandbox with sample chats, star-map memories, stickers, and usage charts — no `wx` or `agy` needed!

---

## Highlights

### 💬 Natural Chats, Good-Cat Etiquette in Groups
- **No uninvited chaos**: Pick exactly which friends and groups the assistant replies to, starting locked-down and safe on fresh installs.
- **Smart group manners**: Wake it up with `@mentions`, custom wake phrases, or a **WeChat pat** — when patted, it replies cleanly without quoting or mentioning anyone and even decides whether to pat back, while completely ignoring pats between other group members, meow~ 😼 Choose **quote / @mention / plain reply** globally or per group, and optionally let it chime in spontaneously. In quote mode, messages that cannot be quoted, including WeChat notes, get a plain reply without an @mention.
- **Voice & rich media**: Let `agy` listen directly to incoming WeChat voice notes, plug in a TTS provider for spoken replies, and send images, videos, albums, links, or contact cards.
- **Shared WeChat notes**: Native shows the assistant the title and excerpt when available. The preview can be shortened. Send the full text or images separately if you want the assistant to review them.
- **Semantic sticker battles**: Auto-collect and organize stickers across **8 categories** (`Joy`, `Affection`, `Sadness`, `Anger`, `Surprise`, `Silliness`, `Everyday`, `Other`), preview semantic match rankings before sending, and tune allowed categories globally or per chat! (≧▽≦)

### 🌌 Long-Term Memory & Full-Screen Star Map (No Spilling Secrets!)
- **Self-growing memory**: After 30 minutes of chat inactivity, background learning distills completed private turns and eligible group messages; at `04:00` server time each night, it clears backlogs, flags opposing preferences, and archives duplicates automatically.
- **Strictly purr-ivate boundaries**: Every recall verifies the receiving audience — **private memories never leak into group chats**, period! 🛡️ Users can also correct or `/forget` their own records anytime.
- **Interactive cosmos UI**: Zoom, search, focus on individual people, filter by privacy tier (`Private L4` → `Global`), export memories, or link your **Native** and **Weixin OC** owner identities seamlessly.

### ⏰ Purr-fect Proactive Drafts & Scheduled Reminders
- **Draft first, send with confidence**: Generate proactive drafts, polish the wording in the console, and confirm delivery with one-use tickets so nothing goes out half-baked.
- **Flexible schedules**: Set one-time or recurring reminders (like a Monday `09:00` meeting ping). Each run starts in a fresh isolated AI session under its creator's **live** permissions, while letting you follow up naturally on recent reports without dragging messy tool steps into everyday chat.

### 🛡️ Cute Outside, Hardcore Pure-Go Security Inside 😼
- **Per-turn identity verification**: Rechecks the speaker's WeChat ID, admin status, and tool scope in Go on every single turn — shared group sessions never leak privileges between speakers.
- **ACP + Scoped MCP**: Drives `agy` over ACP and exposes tightly scoped local MCP tools for history, memory, scheduling, stickers, voice, and WeChat management.
- **Quota shield & offline alerts**: Watches 5-hour and weekly quota pools with automatic hold/recovery, logs structured incidents, runs scheduled SQLite snapshots, and sends SMTP or [Resend](https://resend.com/docs/api-reference/emails/send-email) alerts if WeChat ever drops offline.
- **Zero-CGo lifecycle scripts**: Pure Go single binary — install, upgrade (with automatic pre-update backup and rollback if startup checks fail), and uninstall in one command.

---

## Architecture

```mermaid
flowchart LR
    WX["WeChat\n(Friends & Groups / Weixin OC)"] <-->|"Local HTTP / SSE\nor Long Polling"| AW["Agent WeChat (wx)\n& Weixin OC Adapter"]
    AW <-->|"Inbound Events\n& Outbound Delivery"| CORE["wxagd (Single Go Binary)\nPipeline · Access · Scheduler · Scoped MCP"]
    CORE <-->|"ACP Subprocess\n+ Local MCP Tools"| AGY["Antigravity CLI (agy)\nModels · Vision · Audio"]
    CORE --- DB[("SQLite Dual Stores\nOperational State + Long-Term Memory")]
    UI["Embedded Web Console\n(EN / 中文 · Twilight Glass)"] <-->|"Authenticated HTTP API"| CORE
```

- **Local-first storage & privacy**: Chat history, memories, and scheduled tasks live right in SQLite on your own Linux server. Prompts and relevant context are sent to your configured AI runtime (`agy`), and optional TTS or embedding providers only receive the content they process.

---

## Try It in 30 Seconds (Local Preview)

Wanna play with the console right now, meow? 🐾 No `wx`, no `agy`, and zero real WeChat messages! With **Go 1.27.4+**, just run:

```bash
go run ./cmd/wxagd -preview
```

Open **[http://127.0.0.1:8765](http://127.0.0.1:8765)** and sign in with `admin` / `wx123456` — have fun poking around! (≧▽≦)

- Port `8765` busy? Append `-preview-addr 127.0.0.1:8766` and open `http://127.0.0.1:8766`.
- Press **Ctrl+C** to stop. Every run spins up fresh ephemeral sample data.
- The console follows your browser language on first visit; switch between **English** and **简体中文** on the sign-in screen or in the top-right menu (save any unsaved form edits first!).

---

## Quick Start

Ready to adopt `wxagd` on your Linux server? Follow these 4 easy steps! No Go on the server? Download a prebuilt Linux (`amd64` / `arm64`) archive from [GitHub Releases](https://github.com/Wings-030/WeChat-Agent-Daemon/releases) (or build on another machine) and follow the [Manual Deployment Guide](docs/deployment.md).

### 1. Prepare the server

Use **one regular (non-root) Linux user** for everything below. Make sure you have:
- `systemd --user` support, `git`, `flock`, **Go 1.27.4+**, and **Antigravity CLI** (`agy` in `$PATH`)
- ~~[Agent WeChat (`wx`)](https://thisnick.github.io/agent-wechat/start/install/) for friends & groups — on first use, run `wx daemon install` (skip if already running)~~ *(⚠️ **Not recommended right now**: due to upstream sweep [#1610](https://github.com/thisnick/agent-wechat/issues/1610), do not sign in to `wx` / the Native channel with a real WeChat account — skip this step and use **Weixin OC** instead.)*

### 2. Sign in to `agy`

All chats share one `agy` login. **Skip this step if the same Linux user is already signed in with the default directories:**

```bash
agy acp --gemini-dir "$HOME/.gemini" --app-data-dir antigravity-cli --login
```

### 3. Install & wake up `wxagd`

Run on the server **without `sudo`**:

```bash
git clone https://github.com/Wings-030/WeChat-Agent-Daemon.git
cd WeChat-Agent-Daemon
./install.sh
```

Seeing `wxagd running` means the build, config setup, systemd user service, and startup health check all passed purr-fectly, meow~ 🎉 Both WeChat channels start **disabled** on a fresh install so nothing replies before you're ready!

### 4. Open the console safely

On a remote server, open an SSH tunnel from **your own computer** (keep the terminal open while using the console — never expose port `8765` straight to the public internet!):

```bash
ssh -N -L 8765:127.0.0.1:8765 user@SERVER
```

Open **[http://127.0.0.1:8765](http://127.0.0.1:8765)** and sign in with `admin` / `wx123456`.

---

## First Connection Checklist

1. **Change the console password** — Go to **Agent Settings → Administrator**. All sessions will sign back in with the new password (`agy` login stays active).
2. **Set your WeChat administrator ID** — On the same page, enter the WeChat ID you send commands from. Only add trusted IDs: administrators can execute host commands under the Linux service user.
3. **Pick a model & safe initial reply scope** — Refresh models under **Models and Services**, then under **Reply Scope** start with **Administrators only** and **Group replies off**, and save. *(Heads-up: with default settings, once Native WeChat is enabled, any group the account belongs to can wake the assistant via `@mention`!)*
4. **Connect WeChat** — Under **Overview → Friends and Groups**, pick an existing signed-in `wx` account or scan the QR code. Stop any other client polling that account, then click **Enable Channel**. *(Want admin-only DMs? You can also enable **Weixin OC** with its separate QR binding.)*
5. **Say hi & test!** — DM the assistant from your admin WeChat: send `/help` to test WeChat delivery, then say `"Hello"` to test AI replies. Once both purr along smoothly, open up to friends or selected groups! 🐱✨

---

## Chat Commands

Native checks the sender's WeChat ID on every turn. **In groups, only administrators can use commands** (including custom shortcuts like `/hours`), and they must directly `@mention` the assistant first (e.g. `@Assistant /help`). Replies in groups are visible to everyone.

| Command | What it does | Private chat access |
| --- | --- | --- |
| `/help` | List commands available to you | Allowed users |
| `/reset` | Start a fresh conversation while keeping long-term memories | Allowed users |
| `/forget <ID>` | Forget one of your memories and related records from the same source | Allowed users |
| `/status` | Check service and channel health | Administrators |
| `/pause` | Pause automatic replies | Administrators |
| `/resume` | Resume automatic replies | Administrators |

> **Admin cross-chat powers & pat-backs:** From a DM or an allowed group, administrators can target another chat for pats, voice, videos, albums, contact cards, shared links, group notes, stickers, and local group history (the destination's sticker settings and voice limits apply). When someone pats the assistant, it decides whether to pat back (needs an eligible message from that person; falls back to text if patting fails; never auto-retries unknown outcomes). Administrators reviewing group messages can also view recent pat-back results (up to 100 per group in 24 hours).

---

## Deep-Dive Details

<details>
<summary><strong>🎨 Stickers, Auto-Save & Semantic Search</strong></summary>

- Under **WeChat → Stickers → Saved**, filter by 8 fixed categories (`Joy`, `Affection`, `Sadness`, `Anger`, `Surprise`, `Silliness`, `Everyday`, `Other`) and reassign categories individually or in batches.
- Under **Preferences**, restrict allowed categories globally or per chat. **Semantic search test** previews ranked matches and match reasons without sending anything (uses your configured embedding provider when an index is ready; scores measure ranking, not probability).
- Under **Auto-save**, **Analyze all** fills missing descriptions and outdated vectors, while **Reanalyze all** re-sends images to `agy` (may incur usage/charges). Manual edits on newer records are preserved; legacy annotations without edit history may be replaced, and unknown legacy categories show up as `Other`. Send counts start from retained delivery records.

</details>

<details>
<summary><strong>🧠 Background Memory Learning & Linking Native + Weixin OC</strong></summary>

- **Idle & nightly consolidation**: After 30 minutes of inactivity, background learning processes remaining complete private exchanges and eligible group messages per chat (set `pipeline.idle_review` to `0s` to disable). Independently at `04:00` server local time, the daemon clears backlogs, flags directly opposing preferences, and archives eligible duplicates (missed runs catch up later that day when available).
- **Link Native and OC owner memories**: After sending a DM from each administrator account, pause automatic replies, open **Memory Center**, expand **Identity details** to verify both accounts, click **Link identities**, and resume replies. Existing verified pairs stay active across updates.
  - Both DMs recall earlier personal memories; new facts belong to the shared identity, and corrections follow the original fact.
  - Unlinking restores separate scopes and suspends shared facts until the same pair is linked again. Both linking and unlinking clear related session context and pending learning samples. Group chats never access private memories.

</details>

<details>
<summary><strong>📊 Usage Statistics & Retention</strong></summary>

- Filter **Usage** by server date, model, purpose, channel, account, chat, scheduled task, or session type. Click ranking entries to drill down, click any turn timestamp to inspect response steps and trace IDs, switch the annual heatmap year independently, or export filtered retained turns to CSV (turn timestamps display in browser time).
- **Accounting rules**: One turn can include multiple model responses. Upstream ACP totals take precedence (even if transcript counts disagree); step logs cross-check and supply a derived total only when ACP totals are absent — the two sources are never added together. `—` means unavailable; columns sum available values only; coverage is the share of turns with totals; cache hit rate appears only when input and cache counters are complete and separable. Token volume does not predict subscription quota or billing.
- **Retention & privacy**: Adjust under **Agent Settings → Models and Services** or `usage` in [config.example.yaml](configs/config.example.yaml). Defaults keep **90 days** of turns and **30 days** of steps, rolling expired turns into daily summaries by server date. Turning off `step_details` stops reading step logs; turning off `enabled` pauses persistence and pruning while keeping existing records and live overview stats readable. `/reset` keeps usage records. Only counters, models, timestamps, status, and IDs are stored — never message text, prompts, or tool arguments.

</details>

<details>
<summary><strong>📧 Offline Email Alerts (SMTP / Resend)</strong></summary>

- Under **Agent Settings → Notifications**, choose **SMTP** or **[Resend](https://resend.com/docs/api-reference/emails/send-email)**, fill in sender details and comma-separated recipients (recipients can see each other's addresses), save, and send a test email. Once it arrives, enable alerts and save again.
- Monitors the enabled Native channel only: explicit re-login requests alert immediately; other outages alert after 3 minutes by default. Recovery emails are on by default; a repeat interval of `0` sends one alert per outage. Stopping the service pauses monitoring, and restarting resets the timer.

</details>

---

## Troubleshooting and Maintenance

Run maintenance scripts from the cloned repository as the installation user (for manual installs, see [Manual Updates and Rollback](docs/deployment.md#manual-updates-and-rollback)):

| Task | Command / Location |
| --- | --- |
| Check service status | `systemctl --user status wxagd` |
| Stream live logs | `journalctl --user -u wxagd -f` |
| Inspect errors | **Activity → Error logs** (filter by time, feature, model, or category; retains up to 10,000 entries over 30 days) |
| Restart service | `systemctl --user restart wxagd` |
| Update (requires clean `main` branch) | `./update.sh` |
| Uninstall (keep config, data & backups) | `./uninstall.sh` |
| Uninstall & purge all data after confirmation | `./uninstall.sh --purge` |

<details>
<summary><strong>❓ <code>/help</code> works, but the AI stays silent?</strong></summary>

Built-in commands run locally without calling `agy`. Check that replies aren't paused and click **Refresh models** under **Models and Services**. If that fails, run `agy models` on the server as the installation user and check [Sign-in Troubleshooting](docs/deployment.md#sign-in-troubleshooting).

**Quota protection:** **Overview** shows if a 5-hour or weekly quota pool is exhausted. While held, `wxagd` automatically re-checks at the reset time (the later reset if both are exhausted) and resumes once capacity returns — without switching models or replaying skipped messages. Click **Refresh quota** to check right now, **Release this hold** to allow calls immediately, or toggle **Automatic quota protection** (on by default) under **Agent Settings → Models and Services**.

</details>

<details>
<summary><strong>❓ WeChat account missing from the console?</strong></summary>

Make sure Agent WeChat (`wx`) is running under the **same Linux user** — default installations discover its credentials automatically. For custom paths, see [Native Connection Settings](docs/deployment.md#native-connection-settings).

</details>

<details>
<summary><strong>💾 Backups & File Locations</strong></summary>

Create on-demand snapshots or enable automatic backups under **Data and Backups**. Default installation directory is `~/.local/share/wxagd/current`:
- `config.yaml` — live configuration
- `data/` — operational & memory SQLite databases and media sandbox
- `data/backups/` — verified backup snapshots

</details>

---

## Documentation, Credits & License

- **Docs**: [Manual Deployment & Advanced Settings](docs/deployment.md) · [Example Configuration](configs/config.example.yaml) · [Protocol Contracts (ZH)](docs/contracts.md) · [Memory Architecture (ZH)](docs/memory-architecture.md)
- **Built on**: Huge thanks to `@thisnick`'s [Agent WeChat](https://github.com/thisnick/agent-wechat) for WeChat messaging, paired with Antigravity CLI (`agy`) over ACP!
- **License**: Released under the **[GNU Affero General Public License v3.0 (AGPL-3.0)](LICENSE)**. See [LICENSE](LICENSE) for full terms.

<p align="center">
  <em>Meow~ Happy self-hosting, and may your WeChat assistant always stay smart and cozy! 🐱💜🌟</em>
</p>
