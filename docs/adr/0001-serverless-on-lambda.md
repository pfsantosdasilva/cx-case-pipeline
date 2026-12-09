# 0001. Serverless on AWS Lambda and API Gateway HTTP API

## Context

Support cases arrive in bursts and the service is idle most of the time. The cost target is at most US$ 1 per
month. Containers, an always-on service or any resource that bills per hour (load balancers, NAT gateways,
instances) would cost more than that on their own.

## Decision

- Two Go Lambda functions on `provided.al2023`, `arm64`, 128 MB: `api` (10 s timeout) and `worker` (30 s timeout).
- API Gateway HTTP API in front of `api`, with stage throttling of 10 requests per second and a burst of 20.
- SQS between intake and processing, so peaks wait in the queue instead of breaking the API.
- The same code runs locally: `cmd/api` serves plain HTTP when `AWS_LAMBDA_RUNTIME_API` is not set, and the
  compose stack provides DynamoDB Local and ElasticMQ.
- Infrastructure is Terraform in `infra/`, deployed by GitHub Actions through OIDC. Lambda functions run outside
  a VPC.

## Consequences

- Cost is pay per request: idle time costs nothing, and no hourly resource exists.
- Cold starts add latency to the first request after idle time. This is acceptable for a support pipeline.
- A Lambda invocation is limited in time, so each queue batch must finish before its deadline (see ADR 0004).
- New AWS accounts have a low Lambda concurrency quota, so reserved concurrency is optional in Terraform and
  unset until the quota is raised.
