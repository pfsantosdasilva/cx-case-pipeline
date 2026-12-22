# cx-case-pipeline

[![CI](https://github.com/pfsantosdasilva/cx-case-pipeline/actions/workflows/ci.yml/badge.svg)](https://github.com/pfsantosdasilva/cx-case-pipeline/actions/workflows/ci.yml)

Receives customer support cases from a web form, a signed webhook or `cx-bus` events, classifies them with a small Amazon Bedrock model that can only use read-only tools, and lets deterministic business rules make the final decision, keeping the full decision history of every case. Written in Go on AWS serverless, designed to cost at most US$ 1 per month.

> **About this repository:** this is a public demonstration version of a system I built at the request of a church client.
> The client's version came first and is private. It saw little use, because the client adopted other solutions.
> No client data is included here.

**Live:** https://cases.paulofsantos.com — runs on AWS serverless (Lambda, API Gateway, SQS, DynamoDB, Bedrock)
behind Cloudflare. It is a demo: do not submit real or personal data; every case is deleted about 24 hours after it
is created. Open the link to submit a demo case from the form page; the agent dashboard is private (Cloudflare Access).

> **AI classification on the live demo is waiting for AWS.** Amazon Bedrock is restricted on new AWS accounts
> until they build usage history, so the live service cannot call the model yet. Until then every case takes the
> designed fallback: three attempts, then the human review queue, with the full decision history kept. To see
> real classification, rules and routing, run it locally (`make dev` or `make e2e`), where a fake LLM stands in for
> Bedrock. No code change is needed when access opens.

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

Cases arrive from a web form, a signed webhook or `cx-bus` events. For the first two, the API validates and stores
the case, then queues it. A worker takes it from the queue, asks a small Bedrock model to classify it (with read-only lookup tools), and
applies deterministic rules that choose the action: automatic reply, routing to a team, or the human queue. Every
step is appended to the case history. The model never decides the action. Records expire after 24 hours.

The service also consumes and publishes events on the shared EventBridge bus `cx-bus`, with schemas in
`contracts/events/`:

- **Inbound:** `incident.detected` and `handoff.requested` reach a dedicated SQS queue. The events Lambda checks
  each one against its schema and opens a case that follows the same pipeline.
- **Outbound:** `case.classified` and `case.resolved` are first saved to an outbox in DynamoDB, then published,
  and removed only after the bus accepts them. A sweeper Lambda runs every 15 minutes and publishes any event left
  behind. Event IDs are deterministic, so consumers can ignore repeats.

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

| Service | What it does here | Expected monthly cost at demo traffic |
| --- | --- | --- |
| Lambda (arm64, 128 MB, 4 functions) | API, worker, event intake, outbox sweeper | US$ 0 (free tier: 1M requests, 400,000 GB-s) |
| API Gateway HTTP API | Public entry point behind Cloudflare | < US$ 0.01 (US$ 1 per million requests) |
| SQS | Work queue, event queue, dead-letter queues | US$ 0 (free tier: 1M requests) |
| DynamoDB on-demand | Cases, decision history, outbox, rate limits; TTL deletes after ~24 h | < US$ 0.01 |
| Bedrock Nova Micro | Classification, capped by daily request and token quotas | < US$ 0.05 |
| EventBridge (`cx-bus`) | Inbound and outbound case events | < US$ 0.01 (US$ 1 per million events) |
| CloudWatch Logs + alarms | 7-day retention, DLQ and sweeper alarms | US$ 0 (free tier: 5 GB logs, 10 alarms) |
| SSM Parameter Store, SNS email, Budgets | Secrets, alert emails, budget alerts | US$ 0 (standard parameters, no budget actions) |
| Cloudflare (free plan) | DNS, TLS, Access, rate limiting | US$ 0 |
| **Total** | | **≤ US$ 0.10 expected, US$ 1 budget** |

Measured: **US$ 0.00** month to date (1–17 December 2026, Cost Explorer, tag `project=cx-case-pipeline` and the whole
account), with the service deployed since 3 December.

- Budget alerts: a project budget of US$ 1 (actual and forecast) and account budgets, sent by email.
- Operational alerts by email (SNS + CloudWatch alarms, free tier): a dead-letter queue has messages, or the outbox sweeper fails two runs in a row. Confirm the subscription email once after the first deploy.
- `make cost-report` shows month-to-date cost for the `project` tag and for the account.
- `make kill` stops the API and the worker immediately; `make revive` restores them.

## Custom domain

The domain `cases.paulofsantos.com` lives in Cloudflare, not Route 53. After the first deploy, run `make outputs`
and add the `acm_validation_records` CNAME in Cloudflare DNS as **DNS only** (grey cloud) so ACM can validate the
certificate. The deploy does not wait for it.

## Running it on your own AWS account

You need an AWS account, a GitHub fork of this repository, a domain on Cloudflare, Go, Terraform and the AWS CLI.
Everything below runs from your laptop except the deploy itself, which GitHub Actions does through OIDC (no
long-lived AWS keys).

1. **Configure.** Copy `.env.example` to `.env` and set `ALERT_EMAIL`. In `infra/variables.tf` set `domain_name`
   to your hostname; set `create_event_bus = false` if the account already has a `cx-bus`, and
   `create_account_budget = false` if another project already owns the account budgets. In
   `infra/bootstrap/variables.tf` set `github_sub_prefix` to your repository's OIDC subject
   (`gh api repos/<owner>/<repo>/actions/oidc/customization/sub` shows whether it uses the immutable form).
2. **State bucket.** `make tf-init` prints the commands to create the encrypted, versioned state bucket for your
   account if it does not exist yet.
3. **Deploy and plan roles.** `make bootstrap-plan`, read the plan, then `make bootstrap-apply`. This creates the
   GitHub OIDC provider (only if absent), a deploy role and a read-only plan role. In the GitHub repository set the
   variables `AWS_REGION`, `AWS_DEPLOY_ROLE_ARN`, `AWS_PLAN_ROLE_ARN`, the secret `ALERT_EMAIL`, and an environment
   named `prod` with yourself as required reviewer.
4. **Secrets.** `make webhook-secret`, `make origin-secret` and `make agent-password` store the webhook signing
   secret, the Cloudflare origin secret and the agent password hash in SSM. Values are never printed or written
   to Terraform state.
5. **First deploy.** Push to `main` and approve the `prod` deployment. Then `make outputs` shows the ACM
   validation record and the API Gateway target for your hostname.
6. **Cloudflare.** Add the ACM validation CNAME as DNS only, then your hostname as a proxied CNAME to the API
   Gateway target, with SSL Full (strict). Add a Request Header Transform Rule that sets `X-Origin-Auth` to the
   SSM origin secret (copy it from the AWS console), and a Cloudflare Access application on the `agent` and
   `v1/agent` paths. Optional: a rate-limiting rule and a cache bypass on `/v1/`.
7. **Check.** `make e2e-aws` sends a signed webhook through Cloudflare and follows the case in DynamoDB.
   `make cost-report` shows the month-to-date cost once the `project` cost-allocation tag is activated in Billing.

New AWS accounts may start with a Lambda concurrency quota of 10 (reserved concurrency needs more; request 1000
in Service Quotas) and a Bedrock quota of 0 for every model (open an Account and billing support case). With a
zero Bedrock quota the service still works: every case falls back to the human queue.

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
