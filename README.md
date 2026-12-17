# cx-case-pipeline

[![CI](https://github.com/pfsantosdasilva/cx-case-pipeline/actions/workflows/ci.yml/badge.svg)](https://github.com/pfsantosdasilva/cx-case-pipeline/actions/workflows/ci.yml)

Receives customer support cases from a web form, a signed webhook or `cx-bus` events, classifies them with a small Amazon Bedrock model that can only use read-only tools, and lets deterministic business rules make the final decision, keeping the full decision history of every case. Written in Go on AWS serverless, designed to cost at most US$ 1 per month.

**Live:** https://cases.paulofsantos.com — runs on AWS serverless (Lambda, API Gateway, SQS, DynamoDB, Bedrock)
behind Cloudflare. It is a demo: do not submit real or personal data; every case is deleted about 24 hours after it
is created. Open the link to submit a demo case from the form page; the agent dashboard is private (Cloudflare Access).

## Run locally

Requires Go, Docker with Compose, and no AWS account.

```sh
make dev                           # starts DynamoDB Local + ElasticMQ, then the API on :8080
curl -i localhost:8080/healthz     # 200, process is alive
curl -i localhost:8080/readyz      # 200 when DynamoDB and the SQS queue are reachable, else 503
make test-integration              # checker tests against the compose stack
make down                          # stop and remove the stack
```

Settings come from `.env` (copy `.env.example`); without it, `.env.example` is used.

## End-to-end test

`make e2e` starts the compose stack, the API and the worker, sends a signed webhook, waits for the fake LLM and
rules to classify the case, and checks that a repeated webhook creates no second case. It cleans up after itself
(`E2E_KEEP=1` leaves the stack running).

`make e2e-aws` runs the same flow against production through Cloudflare Access (needs `CF_ACCESS_CLIENT_ID` and
`CF_ACCESS_CLIENT_SECRET` in `.env` and an AWS login). It creates one real test case; set `AGENT_PASSWORD` to also resolve it.

## Build

```sh
make build    # go build ./..., then dist/api.zip and dist/worker.zip (linux/arm64, provided.al2023)
make clean    # remove dist/
docker build -t cx-case-pipeline-api .   # optional: run the API locally in a container
```

`cmd/api` serves API Gateway HTTP API (payload v2) events when `AWS_LAMBDA_RUNTIME_API` is set and runs a plain HTTP server otherwise.

## Design

Cases arrive from a web form or a signed webhook. The API validates and stores the case, then queues it. A
worker takes it from the queue, asks a small Bedrock model to classify it (with read-only lookup tools), and
applies deterministic rules that choose the action: automatic reply, routing to a team, or the human queue. Every
step is appended to the case history. The model never decides the action. Records expire after 24 hours. Events
from other services (`incident.detected`, `handoff.requested`) and the events this service announces
(`case.classified`, `case.resolved`) have schemas in `contracts/events/`; consuming and publishing them is not
built yet.

```
form / signed webhook
        |
   API (Lambda) --> DynamoDB: case + "received" history   (duplicates: same case ID, one case)
        |
      SQS (+ DLQ)
        |
 worker (Lambda) --> quota check --> Bedrock classify (read-only tools)
        |
   rules (pure Go) --> DynamoDB: classified / rule_applied / status history
        |
 agent dashboard and human queue (Cloudflare Access)
```

Decisions are recorded in [docs/adr](docs/adr).

## Guardrails

- The model only classifies; rules decide the action, and low confidence goes to a human
  ([ADR 0003](docs/adr/0003-llm-classifies-rules-decide.md)).
- Small model, temperature 0, 300 output tokens, truncated input, read-only tools, at most four model calls per
  case ([ADR 0004](docs/adr/0004-cost-and-abuse-guardrails.md)).
- Global and per-source daily quotas are checked before each model call; the form is rate limited per visitor.
- Duplicate webhooks create one case, and the worker is idempotent
  ([ADR 0002](docs/adr/0002-single-dynamodb-table.md)).
- Queue with partial batch failures, a dead letter queue after 3 receives, and a fallback to the human queue on
  the last attempt.
- The API is reachable only through Cloudflare (origin header, `execute-api` disabled), and the agent pages sit
  behind Cloudflare Access ([ADR 0005](docs/adr/0005-cloudflare-front-door.md)).
- Secrets are in SSM Parameter Store, never in Terraform state or in the repository.
- Threat model, safeguards, findings from the pre-launch review and accepted risks: [SECURITY.md](SECURITY.md).

## Cost

The design target is at most US$ 1 per month. Everything bills per request: Lambda (arm64, 128 MB), API Gateway
HTTP API, SQS, on-demand DynamoDB with free TTL deletes, SSM standard parameters, and Bedrock Nova Micro. There is
no VPC, NAT gateway, load balancer or always-on compute ([ADR 0001](docs/adr/0001-serverless-on-lambda.md)).
At demo traffic (a few hundred cases a month) these services stay at or near their free tiers, and the daily
model quotas cap the Bedrock spend whatever the traffic. Cloudflare is used on the existing domain.

- Budget alerts: a project budget of US$ 1 (actual and forecast) and account budgets, sent by email.
- Operational alerts by email (SNS + CloudWatch alarms, free tier): a dead-letter queue has messages, or the outbox sweeper fails two runs in a row. Confirm the subscription email once after the first deploy.
- `make cost-report` shows month-to-date cost for the `project` tag and for the account.
- `make kill` stops the API and the worker immediately; `make revive` restores them.

## Custom domain

The domain `cases.paulofsantos.com` lives in Cloudflare, not Route 53. After the first deploy, run `make outputs`
and add the `acm_validation_records` CNAME in Cloudflare DNS as **DNS only** (grey cloud) so ACM can validate the
certificate. The deploy does not wait for it.

## Operations

Laptop only, uses the AWS CLI with `AWS_PROFILE` (default `paulo`; run `aws login --profile paulo` first).

```sh
make kill         # emergency stop: reserved concurrency 0 on the api and worker Lambdas, worker queue mapping disabled
make revive       # undo: restore the Terraform concurrency (api 5, worker 2, events 2, sweeper 1), re-enable the queue mappings
make kill-status  # read-only: reserved concurrency of both functions and the mapping state
make cost-report  # read-only: month-to-date cost for tag project=cx-case-pipeline and for the whole account
```

`make kill` makes the API return errors and keeps queued messages in SQS (the mapping is disabled, so they are not
throttled toward the DLQ). A deploy (`terraform apply`) restores the Terraform settings, so do not approve deploys
while killed. `make cost-report` needs the `project` cost-allocation tag activated once in Billing; Cost Explorer
lags about 24 hours.
