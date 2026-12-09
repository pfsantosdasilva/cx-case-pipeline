# 0005. Cloudflare as the only front door

## Context

The service is public, but the origin (API Gateway) must not be reachable directly, and the agent pages must not
be open to the internet. The domain `paulofsantos.com` is already on Cloudflare, which also provides WAF and rate
limiting at no extra cost.

## Decision

- The API is served on a custom domain (`cases.paulofsantos.com`) with an ACM certificate. DNS stays in
  Cloudflare, so certificate validation is manual and Terraform does not wait for it.
- The default `execute-api` endpoint is disabled.
- Cloudflare adds a secret `X-Origin-Auth` header with a Request Header Transform Rule. The API compares it in
  constant time (`httpapi.RequireOrigin`) and rejects other requests. The secret lives in SSM Parameter Store as a
  SecureString, is created outside Terraform so it never enters the state, and is read at cold start.
- The webhook is authenticated by its own signature, with the secret in SSM.
- The agent pages (`/agent/`) and agent API (`/v1/agent/`) are protected by a Cloudflare Access application. The
  application itself has no login: in-app agent authentication is planned.

## Consequences

- The only way to reach the API is through Cloudflare, so client IP headers set by Cloudflare can be trusted.
- If Access is misconfigured or removed, the agent endpoints are open until in-app authentication exists.
- Cloudflare setup (DNS records, header rule, Access application) is manual and is not defined in Terraform.
