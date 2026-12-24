# Manual deployment and upgrades

[Back to the README](../README.md) · [Simplified Chinese](deployment.zh-CN.md)

- **New installation with Go on the server** — Follow the [quick start](../README.md#quick-start).
- **No Go on the server** — Download a prebuilt Linux (`amd64` / `arm64`) release archive from [GitHub Releases](https://github.com/Wings-030/WeChat-Agent-Daemon/releases), or build on another computer and upload the files as described below.
- **Already installed** — Use [`./update.sh`](../README.md#troubleshooting-and-maintenance) for a script installation or [manual updates and rollback](#manual-updates-and-rollback) for a manual installation.

## Manual deployment

These examples target an x86-64 Linux server. Run `agy`, Agent WeChat and this service under the same regular Linux account. Follow the [server preparation and AI sign-in steps](../README.md#1-prepare-the-server) first. The server needs systemd user services and the runtime tools. Only the build machine needs Git and Go.

### 1. Obtain the Linux binary

You can either download a prebuilt archive from [GitHub Releases](https://github.com/Wings-030/WeChat-Agent-Daemon/releases) or build from source.

**Option A: Download from GitHub Releases (recommended without Go)**

Download `wxagd_<version>_linux_amd64.tar.gz` (or `arm64`) and `checksums.txt` onto the server, verify the checksum, and extract the archive into `$HOME/wxagd-upload`:

```bash
mkdir -m 700 "$HOME/wxagd-upload"
# After downloading the archive and checksums.txt into "$HOME/wxagd-upload":
cd "$HOME/wxagd-upload"
sha256sum -c checksums.txt --ignore-missing
tar -xzf wxagd_*_linux_*.tar.gz --strip-components=1
```

Each release archive already contains `wxagd`, `config.example.yaml`, `wxagd.service`, and `LICENSE`. If you used Option A, skip step 2 and in step 3 replace `install -m 755 wxagd-linux-amd64 "$live/wxagd"` with `install -m 755 wxagd "$live/wxagd"`.

**Option B: Build from source on another machine**

Use Go 1.27.4 or later. From the repository root on the build machine, choose the commands for your operating system.

**Windows PowerShell** — The [build script](../scripts/build-linux.ps1) prints the SHA-256 checksum.

```powershell
./scripts/build-linux.ps1
```

**Linux or macOS**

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

### 2. Upload three files

On the server, create an empty staging directory. If it already exists, check for files you need to keep before uploading. The remaining steps use the default installation paths.

```bash
mkdir -m 700 "$HOME/wxagd-upload"
```

Back on the build machine, run this from the repository root. Replace `user@SERVER` with your server username and address.

```bash
scp dist/wxagd-linux-amd64 configs/config.example.yaml scripts/wxagd.service user@SERVER:wxagd-upload/
```

On the server, run `sha256sum ~/wxagd-upload/wxagd-linux-amd64`. Confirm that the result matches the checksum on the build machine before continuing.

### 3. Install and configure

Run this in Bash on the server for a **new installation only**. If the installation directory or service file already exists, check the existing installation before proceeding. Keep your current configuration.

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

Run `command -v agy` and `echo "$HOME"` to find your actual paths. Open `~/.local/share/wxagd/current/config.yaml` and edit these fields in the existing `runtime.agy` section. Replace `/home/alice` with your own absolute paths. Avoid literal `$HOME` or `~` in YAML.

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

Keep the other settings from the [template](../configs/config.example.yaml). Leave both WeChat channels disabled until you finish setup. By default, the console and MCP listen locally on `127.0.0.1:8765` and `127.0.0.1:8766`.

### 4. Check and start the service

```bash
cd ~/.local/share/wxagd/current
./wxagd -check-config -config config.yaml
```

Wait for `config OK` before starting the service. This checks the file format and settings. Verify AI sign-in and WeChat connectivity in the console.

```bash
loginctl enable-linger "$(id -un)"
systemctl --user daemon-reload
systemctl --user enable --now wxagd.service
systemctl --user status wxagd.service --no-pager
```

If enabling lingering requires extra permissions, ask your server administrator to enable it for this user so the service keeps running after SSH disconnects. Once you see `active (running)`, [open the console](../README.md#4-open-the-console) and finish setup.

## Back up before upgrading

Back up your installation before a manual update. Check available disk space first. These commands stop the service and copy the default installation directory and service file. Note the backup path printed on screen. Back up databases and other files outside the installation directory separately.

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

The backup contains credentials and chat data. Keep it private. If the backup fails, resolve the error before replacing any files.

## Manual updates and rollback

Manual installations lack the marker used by the installer. The `./update.sh` and `./uninstall.sh` scripts only work with script-managed installations.

1. Rebuild the binary. From the build machine, run `scp dist/wxagd-linux-amd64 user@SERVER:wxagd-upload/` and compare checksums. Upload only the new program.
2. [Stop the service and back it up](#back-up-before-upgrading).
3. Run the following on the server. The new binary checks the installed configuration before replacing the old program.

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

**Rollback** — Check the startup error with `journalctl --user -u wxagd -n 50 --no-pager`. To restore the backup, stop the service, rename the live `current` directory to preserve it, copy the entire backed-up `current` directory to its original location, and copy the saved `wxagd.service` back to `~/.config/systemd/user/`. Run `systemctl --user daemon-reload` and `systemctl --user start wxagd`. Restoring older databases also rewinds chat and task history. Check reminders that may have already been sent before resuming delivery.

## Sign-in troubleshooting

Run `agy models` and `agy usage --json` as the installation user to check the model list and quota. The console runs these commands with the CLI’s default login. Conversations use the directories in `runtime.agy`. If the results differ, check the Linux user, `binary_path`, `gemini_dir` and `app_data_dir` first.

If the default login has expired, run the [sign-in command](../README.md#2-sign-in-to-the-ai-service). For custom directories, substitute the two directory arguments from your configuration. Administrators and regular users share this login.

## Native connection settings

The default address is `http://127.0.0.1:6174`. At this address, leave `channels.native.token` empty to read `api-token` from the Agent WeChat data directory. The service checks `AGENT_WECHAT_DATA_DIR` first, then `$XDG_DATA_HOME/agent-wechat`, which usually resolves to `~/.local/share/agent-wechat`.

For a custom directory, run `systemctl --user edit wxagd.service` and add the following with your actual path. This keeps the override when the update script replaces the service file.

```ini
[Service]
Environment="AGENT_WECHAT_DATA_DIR=/absolute/path/to/agent-wechat-data"
```

Save and run `systemctl --user restart wxagd`. For a different token filename or gateway address, set `channels.native.token` and restrict configuration file access to the deployment user.

## Optional services and maintenance

- **Speech and embedding services** — Re-enter the API key if you change the scheme, host or port in the console. Leave the key blank to keep it when changing only the model or path.
- **Email** — SMTP supports implicit TLS and STARTTLS with PLAIN authentication. Re-enter the password if you change SMTP hosts. The console keeps both sets of settings when switching between SMTP and Resend.
- **Script installations** — Regular updates keep the previous version in `~/.local/share/wxagd/previous/current`. Uninstalling leaves your source checkout, personal `agy` login and user lingering in place.
