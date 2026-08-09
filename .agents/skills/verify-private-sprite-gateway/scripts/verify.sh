#!/usr/bin/env bash
# Verifies the wildcard sprite gateway:
#   verify.sh <base-origin> <registered-app> <sprite-url>
# Example:
#   verify.sh https://sprites.andersonapps.ca fly-auth-test https://fly-auth-test-abc12.sprites.app
set -euo pipefail

gateway="${1:?usage: verify.sh <base-origin> <registered-app> <sprite-url>}"
app_name="${2:?usage: verify.sh <base-origin> <registered-app> <sprite-url>}"
sprite_url="${3:?usage: verify.sh <base-origin> <registered-app> <sprite-url>}"
: "${SPRITE_TOKEN:?SPRITE_TOKEN must be supplied through the environment}"
gateway="${gateway%/}"
sprite_url="${sprite_url%/}"
app_origin="https://${app_name}.${gateway#https://}"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Health on the base domain
health_status=$(curl -sS -o "$tmp/health" -w '%{http_code}' "$gateway/healthz")
[[ "$health_status" == 200 ]]
grep -q '"ok":true' "$tmp/health"

# Unauthenticated app request redirects to base-domain login preserving the app host
app_headers=$(curl -sS -D - -o /dev/null "$app_origin/private")
grep -q '^HTTP/.* 302' <<<"$app_headers"
grep -qi "^location: $gateway/auth/login" <<<"$app_headers"
encoded_origin="https%3A%2F%2F${app_name}."
grep -qi "return_to=$encoded_origin" <<<"$app_headers"

# Unregistered subdomain must not proxy
ghost_status=$(curl -sS -o /dev/null -w '%{http_code}' "https://unregistered-zzz.${gateway#https://}/")
[[ "$ghost_status" == 404 ]]

# Dashboard requires authentication
dash_headers=$(curl -sS -D - -o /dev/null "$gateway/dashboard")
grep -q '^HTTP/.* 302' <<<"$dash_headers"
grep -qi "^location: $gateway/auth/login" <<<"$dash_headers"

# Login page renders
login_status=$(curl -sS -o "$tmp/login" -w '%{http_code}' "$gateway/auth/login")
[[ "$login_status" == 200 ]]
grep -q 'Continue with Google' "$tmp/login"

# Cross-origin callback rejected
callback_status=$(curl -sS -o /dev/null -w '%{http_code}' \
  -H 'Origin: https://attacker.invalid' \
  -H 'Content-Type: application/json' \
  --data '{"access_token":"not-a-token"}' \
  "$gateway/auth/callback")
[[ "$callback_status" == 403 ]]

# Direct anonymous sprite access is rejected
direct_status=$(curl -sS -o "$tmp/direct" -w '%{http_code}' "$sprite_url/")
[[ "$direct_status" == 302 || "$direct_status" == 401 || "$direct_status" == 403 ]]
! grep -q '"email"' "$tmp/direct"

# Sprite is reachable with the org token (token passed via curl config file, never argv)
printf 'header = "Authorization: Bearer %s"\nurl = "%s/"\n' "$SPRITE_TOKEN" "$sprite_url" > "$tmp/curl.conf"
chmod 600 "$tmp/curl.conf"
private_status=$(curl -sS -o "$tmp/private" -w '%{http_code}' --config "$tmp/curl.conf")
[[ "$private_status" == 200 ]]
grep -q '"email"' "$tmp/private"

echo "Private Sprite gateway automated checks passed."
