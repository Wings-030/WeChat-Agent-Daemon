#!/usr/bin/env bash
# Run from the source checkout. Only the installed copy contains live data.
set -euo pipefail
umask 077
die() { echo "$*" >&2; exit 1; }
ctl() { systemctl --user "$@"; }
[[ $(uname -s) == Linux && $EUID != 0 ]] || die "Run as the Linux user who uses agy, without sudo."
root="$HOME/.local/share/wxagd"
live="$root/current"
unit="$HOME/.config/systemd/user/wxagd.service"
mode=${1:-}
for tool in systemctl flock; do
    command -v "$tool" >/dev/null || die "Missing $tool"
done
ctl show-environment >/dev/null || die "Log in with a systemd user session."
mkdir -p "$root"
[[ ! -L $root && ! -L $live && ! -L $unit ]] || die "Unexpected symlink in deployment paths."
exec 9>"$root/.lock"
flock -n 9 || die "Deployment already running."
if [[ ! -f $root/.managed ]]; then
    [[ $mode == install && ! -e $live && ! -e $unit && ! -e $root/previous ]] || die "No managed installation or conflicting files."
    touch "$root/.managed"
fi

case "$mode" in
    uninstall)
        [[ $# == 1 || ( $# == 2 && $2 == --purge ) ]] || die "Usage: ./uninstall.sh [--purge]"
        if [[ $# == 2 ]]; then
            read -r -p "Delete installed config, data and update backups in $root? Type DELETE: " answer
            [[ $answer == DELETE ]] || die "Cancelled."
        fi
        if [[ -f $unit ]]; then
            ctl disable --now wxagd.service
            rm -f "$unit"
            ctl daemon-reload
        fi
        rm -f "$live/wxagd"
        if [[ $# == 2 ]]; then
            rm -rf -- "$live" "$root/previous" "$root"/failed.* "$root"/snapshot.*
            rm -f "$root/.managed"
        else
            echo "Config, data and backups retained under $root"
        fi
        exit 0 ;;
    install)
        [[ ! -e $unit ]] || die "Already installed. Run ./update.sh" ;;
    update)
        [[ -x $live/wxagd && -f $unit && -f $live/config.yaml ]] || die "Run ./install.sh first." ;;
    *) die "Unknown deployment action." ;;
esac

for tool in git go agy loginctl; do
    command -v "$tool" >/dev/null || die "Install $tool first."
done
agy=$(type -P agy)
[[ $agy =~ ^/[[:alnum:]_./+@-]+$ && $HOME =~ ^/[[:alnum:]_./+@-]+$ ]] || die "Use simple absolute paths for HOME and agy."
if [[ $mode == install && $(loginctl show-user "$(id -un)" -p Linger --value) != yes ]]; then
    loginctl enable-linger "$(id -un)" || die "Run sudo loginctl enable-linger $(id -un) and retry."
fi
mkdir -p "$live/data" "$(dirname "$unit")"
stage=$(mktemp -d "$root/stage.XXXXXXXX")
stopped=no
switched=no
snapshot=
cleanup() {
    status=$?
    trap - EXIT
    if [[ $stopped == yes ]]; then
        echo "Update failed. Restoring previous service." >&2
        if [[ $switched == yes ]]; then
            ctl stop wxagd.service
            mv "$live" "$root/failed.${stage##*.}"
            mv "$snapshot/current" "$live"
            cp "$snapshot/wxagd.service" "$unit"
            ctl daemon-reload
            ctl reset-failed wxagd.service || true
        fi
        ctl start wxagd.service
    fi
    if [[ $stopped == yes && -n $snapshot ]]; then
        rm -rf -- "$snapshot"
    fi
    rm -rf -- "$stage"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' INT TERM
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.commit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +%FT%TZ)" -o "$stage/wxagd" ./cmd/wxagd
if [[ ! -f $live/config.yaml ]]; then
    sed -e "s|^    binary_path: .*|    binary_path: $agy|" -e "s|/root|$HOME|g" configs/config.example.yaml > "$stage/config.yaml"
    mv "$stage/config.yaml" "$live/"
fi
(cd "$live" && "$stage/wxagd" -check-config -config config.yaml)
if [[ $mode == update ]]; then
    snapshot=$(mktemp -d "$root/snapshot.XXXXXXXX")
    ctl stop wxagd.service
    stopped=yes
    cp -a --reflink=auto "$live" "$snapshot/current"
    cp "$unit" "$snapshot/wxagd.service"
    switched=yes
fi
mv "$stage/wxagd" "$live/wxagd"
install -m 600 scripts/wxagd.service "$unit"
ctl daemon-reload
ctl enable wxagd.service
ctl start wxagd.service
sleep 3
ctl is-active --quiet wxagd.service
stopped=no
if [[ $mode == update ]]; then
    rm -rf -- "$root/previous"
    mv "$snapshot" "$root/previous"
fi
echo "wxagd running. Config: $live/config.yaml"
