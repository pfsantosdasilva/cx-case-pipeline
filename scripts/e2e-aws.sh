#!/usr/bin/env bash
# Production end-to-end check through Cloudflare: signed webhook -> queue -> worker -> case status.
# Creates ONE real test case. Usage: make e2e-aws
set -euo pipefail
cd "$(dirname "$0")/.."

export GOFLAGS="${GOFLAGS:--p=1}"
set -a
. ./.env.example
# shellcheck disable=SC1091
[ -f .env ] && . ./.env
set +a

base="${E2E_BASE_URL:-https://cases.paulofsantos.com}"
table="${E2E_TABLE:-cx-case-pipeline-cases}"
timeout="${E2E_TIMEOUT:-600}"
# The env files carry dummy keys for the local stack; they would win over the profile.
unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN
export AWS_PROFILE="${AWS_PROFILE:-paulo}"
secret_param="/cx-case-pipeline/webhook-secret"
tmp="$(mktemp -d)"
result=FAIL

cleanup() {
  local rc=$?
  rm -rf "$tmp"
  echo "e2e-aws: $result"
  exit $rc
}
trap cleanup EXIT

fail() { echo "e2e-aws FAIL: $*" >&2; exit 1; }
step() { echo "e2e-aws: $*"; }

if [ -z "${CF_ACCESS_CLIENT_ID:-}" ] || [ -z "${CF_ACCESS_CLIENT_SECRET:-}" ]; then
  fail "CF_ACCESS_CLIENT_ID and CF_ACCESS_CLIENT_SECRET must be set (Cloudflare Access service token, put them in .env)"
fi
export CF_ACCESS_CLIENT_ID CF_ACCESS_CLIENT_SECRET

step "checking the AWS login (profile $AWS_PROFILE)"
aws sts get-caller-identity >/dev/null 2>&1 || fail "not logged in to AWS; run: aws login --profile $AWS_PROFILE --remote"

go build -o "$tmp/webhooksign" ./cmd/webhooksign

cf_curl() {
  curl -s --max-time 20 -H "CF-Access-Client-Id: $CF_ACCESS_CLIENT_ID" \
    -H "CF-Access-Client-Secret: $CF_ACCESS_CLIENT_SECRET" "$@"
}

step "/healthz with the service token"
code="$(cf_curl -o /dev/null -w '%{http_code}' "$base/healthz")"
[ "$code" = 200 ] || fail "/healthz with token: expected 200, got $code"
step "public: /healthz without the token is open"
code="$(curl -s --max-time 20 -o /dev/null -w '%{http_code}' "$base/healthz")"
[ "$code" = 200 ] || fail "/healthz without a token: expected 200 (public), got $code"
step "public: the demo form page at / is open"
code="$(curl -s --max-time 20 -o "$tmp/index.html" -w '%{http_code}' "$base/")"
[ "$code" = 200 ] || fail "/ without a token: expected 200 (public), got $code"
grep -q 'id="case-form"' "$tmp/index.html" || fail "/ did not serve the demo form page"
step "agent paths without the token must be refused by Cloudflare Access"
for path in /agent/ /v1/agent/cases; do
  # The app itself answers 401/302 too, so Access is proven by its login redirect.
  loc="$(curl -s --max-time 20 -o /dev/null -w '%{redirect_url}' "$base$path")"
  case "$loc" in *cloudflareaccess.com*) ;; *) fail "$path without a token: not redirected to Cloudflare Access (got '$loc')" ;; esac
done

WEBHOOK_SECRET="$(aws ssm get-parameter --name "$secret_param" --with-decryption --query Parameter.Value --output text)" ||
  fail "could not read $secret_param from SSM"
[ -n "$WEBHOOK_SECRET" ] || fail "$secret_param is empty"

sign() {
  # ORIGIN_AUTH comes from .env.example; clear it so only Cloudflare adds the header.
  ORIGIN_AUTH='' WEBHOOK_SECRET="$WEBHOOK_SECRET" WEBHOOK_URL="$base/v1/webhooks/cases" \
    WEBHOOK_SUBJECT="[e2e test] order status" \
    WEBHOOK_BODY="[e2e test] automated end-to-end check, please ignore. Where is my order?" \
    "$tmp/webhooksign" "$ref"
}

ref="e2e-aws-$(date +%s)-$$"
step "sending webhook $ref"
out="$(sign)"
[[ "$out" == 202* ]] || fail "first webhook: expected 202, got: $out"
id="$(grep -o '"id":"[^"]*"' <<<"$out" | head -n1 | cut -d'"' -f4)"
[ -n "$id" ] || fail "no case id in: $out"

case_status() {
  aws dynamodb get-item --table-name "$table" \
    --key "{\"PK\":{\"S\":\"CASE#$id\"},\"SK\":{\"S\":\"META\"}}" \
    --projection-expression '#s' --expression-attribute-names '{"#s":"status"}' \
    --query 'Item.status.S' --output text
}

step "waiting for case $id to leave 'received' (up to ${timeout}s)"
start="$(date +%s)"
st=received
while :; do
  st="$(case_status)" || fail "dynamodb get-item failed"
  [ "$st" != received ] && [ "$st" != None ] && break
  [ $(( $(date +%s) - start )) -lt "$timeout" ] || fail "case still '$st' after ${timeout}s"
  sleep 15
done
step "final status: $st after $(( $(date +%s) - start ))s"
case "$st" in
  classified | auto_replied | routed | human_queue) ;;
  *) fail "unexpected status: $st" ;;
esac

step "re-sending the same webhook"
out2="$(sign)"
[[ "$out2" == 200* ]] || fail "duplicate: expected 200, got: $out2"
grep -q '"duplicate":true' <<<"$out2" || fail "duplicate flag missing: $out2"
grep -q "\"id\":\"$id\"" <<<"$out2" || fail "duplicate returned a different case id: $out2"

if [ -n "${AGENT_PASSWORD:-}" ]; then
  step "logging in as the agent and resolving case $id"
  jar="$tmp/cookies.txt"
  code="$(cf_curl -o /dev/null -w '%{http_code}' -c "$jar" -H 'Sec-Fetch-Site: same-origin' \
    --data-urlencode "username=${AGENT_USERNAME:-agent}" --data-urlencode "password=$AGENT_PASSWORD" "$base/agent/login")"
  [ "$code" = 303 ] || fail "login: expected 303, got $code"
  code="$(cf_curl -o "$tmp/resolve.json" -w '%{http_code}' -X POST -b "$jar" -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' \
    -d '{"resolution":"e2e-aws: automated test"}' "$base/v1/agent/cases/$id/resolve")"
  [ "$code" = 200 ] || fail "resolve: expected 200, got $code: $(cat "$tmp/resolve.json")"
  st="$(case_status)"
  [ "$st" = resolved ] || fail "case not 'resolved' after resolve: $st"
else
  step "skip resolve (AGENT_PASSWORD not set)"
fi

result=PASS
