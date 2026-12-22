# 0004. Cost and abuse guardrails

## Context

The service is public and calls a paid model. An abusive visitor, a retry loop or a mistake must not turn into a
large bill. The budget is US$ 1 per month per project.

## Decision

- Model: Amazon Nova Micro (`amazon.nova-micro-v1:0`), temperature 0, output limited to 300 tokens, subject cut
  to 300 and body to 4000 characters before the call. A case makes at most four model calls (three tool rounds
  plus the final answer). The worker role may invoke only that model.
- Quotas are checked before each model call, in DynamoDB counters over 24 hour windows: a global daily limit
  (default 200 calls) and a per-source daily limit (default 100). Once a source is denied it cannot consume the
  global budget.
- Per-visitor limit: the web form is rate limited per visitor (default window 10 minutes) at intake, and a case
  causes a bounded number of model calls, so no separate per-visitor model quota exists.
- Input limits: 64 KiB for webhook bodies, subject up to 200 and body up to 5000 characters.
- Queue: batch size 3, partial batch failures, visibility timeout 180 s (six times the worker timeout), dead
  letter queue after 3 receives. Messages are not started when too little time remains before the Lambda
  deadline. On the last delivery a transient error moves the case to the human queue instead of leaving it
  behind in the DLQ.
- Concurrency: the worker queue mapping allows at most 2 concurrent invocations, and API Gateway throttles the
  stage. Reserved concurrency is supported but unset until the account quota allows it.
- Budgets: a project budget (US$ 1, alerts on actual and forecast spend) and account budgets, by email.
  CloudWatch log groups keep 7 days.
- Kill switch: `make kill` sets reserved concurrency to 0 on both functions and disables the queue mapping;
  `make revive` undoes it.

## Consequences

- Worst-case model spend per day is bounded by the global quota, whatever the traffic.
- When a quota is exhausted, cases wait or go to a human instead of being classified.
- CloudWatch alarms, defined in `infra/modules/alarms`, send an email when a dead letter queue has messages or the
  outbox sweeper fails two runs in a row.
