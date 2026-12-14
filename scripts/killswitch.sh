#!/usr/bin/env bash
# Emergency stop / restore for the Lambda functions. Laptop only (AWS CLI, AWS_PROFILE/AWS_REGION from make).
# usage: killswitch.sh kill|revive|status
set -euo pipefail

API_FN="${API_FN:-cx-case-pipeline-api}"
WORKER_FN="${WORKER_FN:-cx-case-pipeline-worker}"
EVENTS_FN="${EVENTS_FN:-cx-case-pipeline-events}"
SWEEPER_FN="${SWEEPER_FN:-cx-case-pipeline-sweeper}"

# Reserved concurrency restored by revive. Keep in step with reserved_concurrency in infra/variables.tf.
API_CONCURRENCY="${API_CONCURRENCY:-5}"
WORKER_CONCURRENCY="${WORKER_CONCURRENCY:-2}"
EVENTS_CONCURRENCY="${EVENTS_CONCURRENCY:-2}"
SWEEPER_CONCURRENCY="${SWEEPER_CONCURRENCY:-1}"

# Event source mappings of the queue consumers (worker and events).
esm_uuids() {
  local fn
  for fn in "$WORKER_FN" "$EVENTS_FN"; do
    aws lambda list-event-source-mappings --function-name "$fn" --query 'EventSourceMappings[].UUID' --output text
  done
}

kill_all() {
  local fn uuid
  # Stop polling first so no message is throttled toward the DLQ.
  for uuid in $(esm_uuids); do
    aws lambda update-event-source-mapping --uuid "$uuid" --no-enabled >/dev/null
    echo "disabled event source mapping $uuid"
  done
  for fn in "$API_FN" "$WORKER_FN" "$EVENTS_FN" "$SWEEPER_FN"; do
    aws lambda put-function-concurrency --function-name "$fn" --reserved-concurrent-executions 0 >/dev/null
    echo "set reserved concurrency of $fn to 0"
  done
  echo "KILLED. A deploy (terraform apply) restores the Terraform settings; do not approve deploys while killed."
}

revive_all() {
  local fn uuid
  # Restore the Terraform values (infra/variables.tf), so the next plan shows no drift.
  local pair
  for pair in "$API_FN=$API_CONCURRENCY" "$WORKER_FN=$WORKER_CONCURRENCY" "$EVENTS_FN=$EVENTS_CONCURRENCY" "$SWEEPER_FN=$SWEEPER_CONCURRENCY"; do
    fn="${pair%%=*}"
    aws lambda put-function-concurrency --function-name "$fn" --reserved-concurrent-executions "${pair#*=}" >/dev/null
    echo "set reserved concurrency of $fn to ${pair#*=}"
  done
  for uuid in $(esm_uuids); do
    aws lambda update-event-source-mapping --uuid "$uuid" --enabled >/dev/null
    echo "enabled event source mapping $uuid"
  done
  echo "REVIVED."
}

status() {
  local fn c uuid state
  for fn in "$API_FN" "$WORKER_FN" "$EVENTS_FN" "$SWEEPER_FN"; do
    c="$(aws lambda get-function-concurrency --function-name "$fn" --query ReservedConcurrentExecutions --output text)"
    case "$c" in None | "") c="unreserved" ;; esac
    echo "$fn reserved concurrency: $c"
  done
  for uuid in $(esm_uuids); do
    state="$(aws lambda get-event-source-mapping --uuid "$uuid" --query State --output text)"
    echo "event source mapping $uuid state: $state"
  done
}

case "${1:-}" in
  kill) kill_all ;;
  revive) revive_all ;;
  status) status ;;
  *) echo "usage: $0 kill|revive|status" >&2; exit 2 ;;
esac
