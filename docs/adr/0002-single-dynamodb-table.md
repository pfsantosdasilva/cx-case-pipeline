# 0002. One DynamoDB table with a 24 hour TTL

## Context

The service stores cases, their decision history, idempotency information and rate-limit counters. Access is by
case ID, plus a listing for the agent dashboard. Records must expire after 24 hours, and the table must cost
nothing when idle.

## Decision

- One table, on-demand billing, encrypted with the AWS-owned key, no point-in-time recovery.
- Keys are `PK` and `SK`. A case is `CASE#<id>` / `META`; its history entries are `CASE#<id>` / `HIST#<entry id>`;
  rate-limit and quota counters are `RATE#<key>` / `<window start>`.
- The case ID is the idempotency key: a case is created with a conditional write
  (`attribute_not_exists(PK)`), so a repeated webhook creates no second case.
- Every item carries `expires_at` (creation time plus 24 hours) and the table has TTL enabled on it.
- History is append-only. Entry kinds are `received`, `classified`, `rule_applied`, `status_changed` and
  `resolved`.
- The dashboard list filters on `SK = META`; there is no secondary index.

## Consequences

- Reads and writes are billed per request, and TTL deletions are free.
- The dashboard list is a filtered scan. This is acceptable only because records expire after 24 hours and
  demo volume is small. A global secondary index would be needed for larger volumes.
- TTL deletion is not immediate, so expired items can be visible for a while after `expires_at`.
