#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
if [[ -n $(git status --porcelain) || $(git branch --show-current) != main ]]; then
    echo "Update requires a clean main branch." >&2
    exit 1
fi
git pull --ff-only origin main
exec bash scripts/deploy.sh update
