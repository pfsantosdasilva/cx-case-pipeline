#!/usr/bin/env bash
# Local end-to-end regression gate: webhook -> queue -> worker -> classified case.
# Usage: make e2e   (E2E_KEEP=1 keeps the compose stack running afterwards)
set -euo pipefail
cd "$(dirname "$0")/.."

export GOFLAGS="${GOFLAGS:--p=1}"
# Defaults from .env.example, overridden by a local .env if there is one.
set -a
. ./.env.example
# shellcheck disable=SC1091
[ -f .env ] && . ./.env
set +a

base="http://localhost${HTTP_ADDR:-:8080}"
tmp="$(mktemp -d)"
pids=()
result=FAIL

cleanup() {
  local rc=$?
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  for p in "${pids[@]}"; do wait "$p" 2>/dev/null || true; done
  [ $rc -eq 0 ] || { echo "--- api log"; tail -n 15 "$tmp/api.log" 2>/dev/null || true
                     echo "--- worker log"; tail -n 15 "$tmp/worker.log" 2>/dev/null || true; }
  rm -rf "$tmp"
  [ "${E2E_KEEP:-}" = 1 ] || docker compose down -v >/dev/null 2>&1 || true
  echo "e2e: $result"
  exit $rc
}
trap cleanup EXIT

fail() { echo "e2e FAIL: $*" >&2; exit 1; }
step() { echo "e2e: $*"; }

# The stack is removed with its volumes at the end, so every run starts clean.
docker compose up -d --wait
go build -o "$tmp/localsetup" ./cmd/localsetup
go build -o "$tmp/api" ./cmd/api
go build -o "$tmp/worker" ./cmd/worker
go build -o "$tmp/webhooksign" ./cmd/webhooksign
go build -o "$tmp/buspeek" ./cmd/buspeek

"$tmp/localsetup" >/dev/null
"$tmp/api" >"$tmp/api.log" 2>&1 & pids+=($!)
"$tmp/worker" >"$tmp/worker.log" 2>&1 & pids+=($!)

step "waiting for the API"
for _ in $(seq 30); do
  curl -fs -o /dev/null -H "X-Origin-Auth: $ORIGIN_AUTH" "$base/healthz" && break
  kill -0 "${pids[0]}" 2>/dev/null || fail "api exited early"
  sleep 1
done
curl -fs -o /dev/null -H "X-Origin-Auth: $ORIGIN_AUTH" "$base/healthz" || fail "/healthz not ready after 30s"

jar="$tmp/cookies.txt"
step "agent API without a session must be refused"
code="$(curl -s -o /dev/null -w '%{http_code}' -H "X-Origin-Auth: $ORIGIN_AUTH" "$base/v1/agent/cases")"
[ "$code" = 401 ] || fail "agent API without cookie: expected 401, got $code"
code="$(curl -s -o /dev/null -w '%{http_code}' -H "X-Origin-Auth: $ORIGIN_AUTH" -H 'Sec-Fetch-Site: same-origin' --data-urlencode "username=$AGENT_USERNAME" --data-urlencode "password=wrong" "$base/agent/login")"
[ "$code" = 401 ] || fail "login with a wrong password: expected 401, got $code"
step "logging in as the agent"
code="$(curl -s -o /dev/null -w '%{http_code}' -c "$jar" -H "X-Origin-Auth: $ORIGIN_AUTH" -H 'Sec-Fetch-Site: same-origin' \
  --data-urlencode "username=$AGENT_USERNAME" --data-urlencode "password=local-dev-agent-password" "$base/agent/login")"
[ "$code" = 303 ] || fail "login: expected 303, got $code"

agent_get() { curl -fs -b "$jar" -H "X-Origin-Auth: $ORIGIN_AUTH" "$base$1"; }
ref="e2e-$(date +%s)-$$"

step "sending webhook $ref"
out="$("$tmp/webhooksign" "$ref")"
[[ "$out" == 202* ]] || fail "first webhook: expected 202, got: $out"
id="$(grep -o '"id":"[^"]*"' <<<"$out" | head -n1 | cut -d'"' -f4)"
[ -n "$id" ] || fail "no case id in: $out"

step "waiting for case $id to leave 'received'"
detail=""
for _ in $(seq 30); do
  detail="$(agent_get "/v1/agent/cases/$id")" || fail "agent case API request failed"
  grep -q '"status":"received"' <<<"$detail" || break
  sleep 1
done
grep -q '"status":"received"' <<<"$detail" && fail "case still 'received' after 30s (worker not processing?)"
for kind in classified rule_applied; do
  grep -q "\"kind\":\"$kind\"" <<<"$detail" || fail "history has no '$kind' entry: $detail"
done

step "re-sending the same webhook"
out2="$("$tmp/webhooksign" "$ref")"
[[ "$out2" == 200* ]] || fail "duplicate: expected 200, got: $out2"
grep -q '"duplicate":true' <<<"$out2" || fail "duplicate flag missing: $out2"
grep -q "\"id\":\"$id\"" <<<"$out2" || fail "duplicate returned a different case id: $out2"

step "resolving case $id"
code="$(curl -s -o "$tmp/resolve.json" -w '%{http_code}' -X POST -b "$jar" -H "X-Origin-Auth: $ORIGIN_AUTH" -H 'Sec-Fetch-Site: same-origin' \
  -H 'Content-Type: application/json' -d '{"resolution":"e2e: handled by an agent"}' "$base/v1/agent/cases/$id/resolve")"
[ "$code" = 200 ] || fail "resolve: expected 200, got $code: $(cat "$tmp/resolve.json")"
detail="$(agent_get "/v1/agent/cases/$id")" || fail "agent case API request failed after resolve"
grep -q '"status":"resolved"' <<<"$detail" || fail "case not 'resolved' after resolve: $detail"
grep -q '"kind":"resolved"' <<<"$detail" || fail "history has no 'resolved' entry: $detail"

step "a POST without Origin or Sec-Fetch-Site must be refused"
code="$(curl -s -o /dev/null -w '%{http_code}' -H "X-Origin-Auth: $ORIGIN_AUTH" --data-urlencode "username=$AGENT_USERNAME" --data-urlencode "password=wrong" "$base/agent/login")"
[ "$code" = 403 ] || fail "login without Origin/Sec-Fetch-Site: expected 403, got $code"

step "checking the events published to bus-out"
for ev in case.classified case.resolved; do
  seen=""
  for _ in $(seq 10); do
    seen="$("$tmp/buspeek" 2>/dev/null | grep "\"detail-type\":\"$ev\"" | grep -c "\"case_id\":\"$id\"" || true)"
    [ "$seen" = 0 ] || break
    sleep 1
  done
  [ "$seen" = 1 ] || fail "expected one $ev for case $id on bus-out, saw $seen"
done

step "logging out must revoke the session cookie"
cp "$jar" "$tmp/old-cookies.txt"
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST -b "$jar" -H "X-Origin-Auth: $ORIGIN_AUTH" -H 'Sec-Fetch-Site: same-origin' "$base/agent/logout")"
[ "$code" = 303 ] || fail "logout: expected 303, got $code"
code="$(curl -s -o /dev/null -w '%{http_code}' -b "$tmp/old-cookies.txt" -H "X-Origin-Auth: $ORIGIN_AUTH" "$base/v1/agent/cases")"
[ "$code" = 401 ] || fail "old cookie after logout: expected 401, got $code"

result=PASS
