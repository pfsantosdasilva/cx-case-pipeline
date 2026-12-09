# cx-case-pipeline

[![CI](https://github.com/PaulinhoEletron/cx-case-pipeline/actions/workflows/ci.yml/badge.svg)](https://github.com/PaulinhoEletron/cx-case-pipeline/actions/workflows/ci.yml)

Receives customer support cases from a web form, a signed webhook or `cx-bus` events, classifies them with a small Amazon Bedrock model that can only use read-only tools, and lets deterministic business rules make the final decision, keeping the full decision history of every case. Written in Go on AWS serverless, designed to cost at most US$ 1 per month.

Status: under construction.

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

## Build

```sh
make build    # go build ./..., then dist/api.zip and dist/worker.zip (linux/arm64, provided.al2023)
make clean    # remove dist/
docker build -t cx-case-pipeline-api .   # optional: run the API locally in a container
```

`cmd/api` serves API Gateway HTTP API (payload v2) events when `AWS_LAMBDA_RUNTIME_API` is set and runs a plain HTTP server otherwise.

## Custom domain

The domain `cases.paulofsantos.com` lives in Cloudflare, not Route 53. After the first deploy, run `make outputs`
and add the `acm_validation_records` CNAME in Cloudflare DNS as **DNS only** (grey cloud) so ACM can validate the
certificate. The deploy does not wait for it.

## Operations

Laptop only, uses the AWS CLI with `AWS_PROFILE` (default `paulo`; run `aws login --profile paulo` first).

```sh
make kill         # emergency stop: reserved concurrency 0 on the api and worker Lambdas, worker queue mapping disabled
make revive       # undo: remove the concurrency cap, re-enable the queue mapping
make kill-status  # read-only: reserved concurrency of both functions and the mapping state
make cost-report  # read-only: month-to-date cost for tag project=cx-case-pipeline and for the whole account
```

`make kill` makes the API return errors and keeps queued messages in SQS (the mapping is disabled, so they are not
throttled toward the DLQ). A deploy (`terraform apply`) restores the Terraform settings, so do not approve deploys
while killed. `make cost-report` needs the `project` cost-allocation tag activated once in Billing; Cost Explorer
lags about 24 hours.
