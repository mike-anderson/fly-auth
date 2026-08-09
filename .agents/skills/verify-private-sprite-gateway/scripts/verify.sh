#!/usr/bin/env bash
set -euo pipefail

gateway="${1:?usage: verify.sh <gateway-origin> <sprite-url>}"
sprite_url="${2:?usage: verify.sh <gateway-origin> <sprite-url>}"
: "${SPRITE_TOKEN:?SPRITE_TOKEN must be supplied through the environment}"
gateway="${gateway%/}"
sprite_url="${sprite_url%/}"

health_status=$(curl -sS -o /tmp/fly-auth-health -w '%{http_code}' "$gateway/healthz")
trap 'rm -f /tmp/fly-auth-health /tmp/fly-auth-login /tmp/fly-auth-direct /tmp/fly-auth-private' EXIT
[[ "$health_status" == 200 ]]
grep -q '"ok":true' /tmp/fly-auth-health

root_headers=$(curl -sS -D - -o /dev/null "$gateway/")
grep -q '^HTTP/.* 302' <<<"$root_headers"
grep -qi "^location: $gateway/auth/login" <<<"$root_headers"

login_status=$(curl -sS -o /tmp/fly-auth-login -w '%{http_code}' "$gateway/auth/login")
[[ "$login_status" == 200 ]]
grep -q 'Continue with Google' /tmp/fly-auth-login

callback_status=$(curl -sS -o /dev/null -w '%{http_code}' \
  -H 'Origin: https://attacker.invalid' \
  -H 'Content-Type: application/json' \
  --data '{"access_token":"not-a-token"}' \
  "$gateway/auth/callback")
[[ "$callback_status" == 403 ]]

direct_status=$(curl -sS -o /tmp/fly-auth-direct -w '%{http_code}' "$sprite_url/")
[[ "$direct_status" == 302 || "$direct_status" == 401 || "$direct_status" == 403 ]]
! grep -q '"email"' /tmp/fly-auth-direct

private_status=$(
  printf 'header = "Authorization: Bearer %s"\nurl = "%s/"\n' "$SPRITE_TOKEN" "$sprite_url" |
    curl -sS -o /tmp/fly-auth-private -w '%{http_code}' --config -
)
[[ "$private_status" == 200 ]]
grep -q '"email"' /tmp/fly-auth-private

echo "Private Sprite gateway automated checks passed."
