#!/usr/bin/env bash
set -euo pipefail

sprite_name="${1:-fly-auth-test}"
skill_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
remote_dir="/home/sprite/fly-auth-diagnostic"

sprite info "$sprite_name" >/dev/null
sprite file push -s "$sprite_name" -p \
  "$skill_dir/assets/identity_server.py" \
  "$remote_dir/identity_server.py"

if sprite exec -s "$sprite_name" -- sprite-env services get identity-diagnostic >/dev/null 2>&1; then
  sprite exec -s "$sprite_name" -- sprite-env services restart identity-diagnostic --duration 5s
else
  sprite exec -s "$sprite_name" -- sprite-env services create identity-diagnostic \
    --cmd python3 \
    --args "$remote_dir/identity_server.py" \
    --http-port 8080 \
    --duration 5s
fi

sprite config update "$sprite_name" --url-auth sprite --private-access org_users
sprite exec -s "$sprite_name" -- curl --fail --silent --show-error http://127.0.0.1:8080/
sprite info "$sprite_name"
