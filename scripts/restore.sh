#!/bin/sh
# Run from the daemon working directory with the same service account.
set -eu
[ "$#" -eq 3 ] && [ -n "$3" ] || { echo 'usage: restore.sh BINARY CONFIG SNAPSHOT_ID' >&2; exit 2; }
scope=
if [ "$PWD" = "$HOME/.local/share/wxagd/current" ]; then
    scope=--user
fi
systemctl ${scope:+"$scope"} stop wxagd.service
"$1" -config "$2" -restore-backup "$3"
echo "Restore complete. Review the configuration and run systemctl ${scope:+$scope }start wxagd.service when ready."
