# Security

cx-case-pipeline is a small customer-experience case service written in Go. A web form and a signed webhook
create cases, a worker classifies each case with a small Amazon Bedrock model, and deterministic rules decide what
happens next. Support agents work the queue in a dashboard behind a login. It runs on AWS Lambda behind an API
Gateway HTTP API and is reachable only through Cloudflare. Cases and their history are set to expire after 24 hours.
It is a demo project: please do not submit real or personal data.

## Threat model
**Assets worth protecting** — the AWS bill (the model and request volume are the only cost levers), the AWS
account and its secrets (webhook secret, origin secret, agent password hash, session key), availability of the
case pipeline, case content (which may contain a visitor's email address), and the agent area.

**Who is assumed to attack** — anonymous internet users who can read this source code and send requests at volume,
including inputs written to manipulate the language model; a holder of a leaked or guessed webhook secret; a
producer on the shared event bus that sends malformed or replayed events.

**Out of scope** — a compromised AWS, Cloudflare or GitHub account, vulnerabilities in AWS or Cloudflare
themselves, and volumetric DDoS (absorbed by Cloudflare).

## Intentionally open
- The web form (`POST /v1/cases`) takes no login. It is bounded: a per-visitor rate limit, a global daily cap on
  form cases, strict body and field limits, API Gateway throttling, and the daily model quotas below.
- The webhook (`POST /v1/webhooks/cases`) is open to the internet but every request must carry a valid HMAC
  signature with a timestamp. Without the secret nothing is accepted.
- The agent area (`/agent/*`, `/v1/agent/*`) needs a password login with a server-side session, and in
  production it also sits behind Cloudflare Access.
- Cases expire after 24 hours (DynamoDB TTL). Do not submit real or personal data.

## Safeguards
| Area | Safeguard |
| --- | --- |
| Origin lock | The default `execute-api` endpoint is disabled. Cloudflare adds an `X-Origin-Auth` header, rate-limits `/v1/*` per client address (20 requests per 10 seconds) and does not cache `/v1/*`. The app answers `403 {"error":"forbidden"}` to every request without the right origin header (constant-time compare, secret read from SSM). The visitor IP is taken from `CF-Connecting-IP`, which is only trustworthy because of this lock. |
| Cost | API Gateway stage throttle 10 req/s (burst 20); `POST /v1/cases` 1 req/s (burst 5); `POST /agent/login` 1 req/s (burst 3); reserved concurrency api 5, worker 2, events 2, sweeper 1; queue consumers limited to 2 concurrent invocations; 128 MB Lambdas with 10-30 s timeouts; log retention 7 days; AWS Budgets at US$ 1 per project and US$ 2 / US$ 5 per account; DLQ and sweeper alarms by email; `make kill` sets reserved concurrency to 0 and disables the queue mappings, `make revive` restores them. |
| Form limits | 16 KiB body, JSON only with known fields, subject up to 200 and body up to 5000 characters, optional email validated. Per visitor: 5 submissions per 10 minutes (`FORM_RATE_LIMIT`, `FORM_RATE_WINDOW`), then `429 rate_limited` with `Retry-After`. Global: 200 form cases per UTC day (`FORM_DAILY_CAP`), then `429 daily_limit`. If the limiter store fails the form answers `503` (fail closed). |
| Webhook | 64 KiB body, HMAC-SHA256 over timestamp and body, timestamp within 5 minutes, constant-time compare, one generic `401` for every signature failure. Cases are keyed on `external_ref`, so a replay or duplicate creates one case. |
| Visitor key | The limiter key and log field is a salted HMAC of the client address (the /64 prefix for IPv6). The salt is derived from the session key. Raw addresses are never stored or logged. |
| LLM guardrails | Small model (Amazon Nova Micro), temperature 0, 300 output tokens, subject cut to 300 and body to 4000 characters, case text sent as untrusted data. At most three read-only tool rounds (four model calls) per case over embedded demo data, with strict input patterns. Daily quotas are checked before every model call: 200 calls globally and 100 per source (`LLM_DAILY_LIMIT`, `LLM_SOURCE_DAILY_LIMIT`); a denied source cannot consume the global budget. The worker role may invoke exactly one model. |
| Model output | The reply is size-capped, decoded strictly (no unknown fields, no trailing data) and validated against closed enums, a 0-1 confidence and conservative ID patterns. Invalid output sends the case to the human queue. The model never chooses the action: a pure-Go rules engine does, and below 0.70 confidence a person decides. |
| Queues | Partial batch failures, visibility timeout at least 6x the function timeout, dead-letter queue after 3 receives, alarm when a DLQ is not empty, on the last delivery a case moves to the human queue instead of rotting in the DLQ. Every consumer is idempotent (deterministic case and history IDs, conditional writes, version checks). |
| Events | Inbound events arrive through one bus rule that matches source and detail-type, into an SQS queue whose policy only accepts that rule. The consumer re-checks the source, validates `detail` against the JSON schema in `contracts/events/`, and drops unknown or invalid events without retrying. The case ID derives from `detail.event_id`, so a producer retry or replay opens no second case. Outbound events go through an outbox in the table and are published at least once. |
| Agent auth | Password stored as a PBKDF2-SHA256 hash in SSM; username and password are always both checked in the same time. Login is limited to 5 attempts per minute per visitor (`LOGIN_RATE_LIMIT`, `LOGIN_RATE_WINDOW`) in DynamoDB, shared by all instances, `429` with `Retry-After`. Sessions are HMAC-signed cookies backed by a server-side record: 8 hours, revoked on logout. Cookie flags `HttpOnly`, `Secure`, `SameSite=Strict`. State-changing requests need `Sec-Fetch-Site` of `same-origin` or `none`, or a matching `Origin`; with neither they are refused. If the hash, key or session store is missing, agent routes answer `503` and never open. The "resolved by" name comes from the session, not from a request header. |
| Headers | Every response, including the origin-check `403`, carries `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `X-Frame-Options: DENY`, a restrictive `Permissions-Policy`, `Cross-Origin-Opener-Policy` and `Cross-Origin-Resource-Policy` of same-origin, HSTS, `Cache-Control: no-store` and a locked-down CSP. Pages use a CSP without inline script or style and `object-src 'none'`. |
| Errors and logs | Clients get short fixed error codes; SDK errors, ARNs and table names are logged server side only. Logs hold case IDs and pseudonymous visitor keys, not raw IPs, passwords or typed usernames (only the length). `/healthz` and `/readyz` return only `ok` or `unavailable`, no version or check names. Unknown routes give `404`, other methods `405`. |
| Data and retention | One DynamoDB table, encrypted at rest, every item carries a 24-hour `expires_at`. Sessions and rate-limit counters expire the same way. Queues use SQS-managed encryption; the inbound events DLQ keeps messages for 1 day, the cases DLQ for 4 days (case IDs only). Secrets are SSM SecureStrings created outside Terraform, so they never appear in Terraform state, in Lambda environment variables or in the repository. |
| IAM | One role per function with only the DynamoDB, SQS, EventBridge, SSM and Bedrock actions its code calls, on exact resource ARNs (the table and its one index, the two queues, the one bus, four named parameters, one model). No wildcard resources except where AWS offers none. |
| Deploy and CI | No long-lived AWS keys: GitHub Actions use OIDC. The deploy role trusts only this repository's `prod` environment, which needs a reviewer and is limited to selected branches; the plan role trusts only pull requests from this repository and has read-only access, with an explicit deny on this project's SSM parameters. The deploy role cannot modify itself, the plan role or the OIDC provider. Terraform applies the saved, cost-checked plan. |
| Supply chain | `govulncheck` in CI and run for this review (no findings), gitleaks on every commit, Terraform format and validation on every pull request, Go and GitHub Actions pinned (actions by commit SHA, images by digest), provider lock file committed, Dependabot enabled, cost check rejects forbidden resource types and unbounded log groups. |

## Findings from the pre-launch self-review
The review combined reading the source and `infra/` with probes against the deployed service through
Cloudflare: direct calls to the AWS endpoint (disabled) and to the API Gateway domain without or with a wrong
origin header (`403`), forged client-address headers, unknown methods and debug paths, oversized, malformed and
deeply nested bodies, unsigned webhooks, bursts against the form, CSRF and session revocation on the agent login,
and the kill switch. Every finding below was fixed before launch, with a regression test where practical.

| Severity | Finding | Fix |
| --- | --- | --- |
| Medium | JSON API responses and the origin-check `403` had no security headers; the HTML CSP lacked `object-src` and several hardening headers were missing. | One outermost middleware sets the full header set on every response; pages keep a stricter CSP with `object-src 'none'`. |
| Medium | The login limiter lived in each Lambda instance's memory, keyed on the raw address, so it did not hold across instances and an IPv6 attacker could rotate inside a /64. | Limiter moved to DynamoDB (atomic, shared by all instances) and keyed on the salted /64-aware visitor key. |
| Medium | Raw client addresses were stored in rate-limit items and written to logs. | The raw address is no longer stored or logged; only the salted visitor key is. |
| Medium | The read-only CI plan role could read this project's SecureString parameters from pull-request workflows. | Explicit deny on reading the project's parameters, on both the parameter path and its children. |
| Medium | No alarm when a dead-letter queue filled up, so failed messages could sit unnoticed. | CloudWatch alarms on both DLQs email the owner. |
| Medium | Lambda concurrency was unreserved and the two public write routes had no throttle of their own, so a request flood could raise cost and starve other functions. | Reserved concurrency per function and explicit per-route throttles on the form and login routes. |
| Medium | A botnet spreading requests over many addresses could use up the global model budget through the form, which had only a per-visitor limit. | Added a global daily cap on form cases, checked after validation so malformed requests do not use it. |
| Medium | The same inbound event sent twice by a producer could open two cases, because the case ID used a per-delivery envelope ID. | The case ID derives from the producer's stable `event_id`. |
| Low | The CSRF check accepted state-changing requests that carried no `Origin` header. | Requests with neither `Sec-Fetch-Site` nor `Origin` are refused; same-origin form posts keep working. |
| Low | Logging out only cleared the cookie, so a copied cookie stayed valid until it expired; a client-supplied header could override the "resolved by" name. | Sessions have a server-side record that logout deletes; the name comes from the session only. |
| Low | `/healthz` returned the build version and `/readyz` named its checks. | Both return only a status word. |
| Low | A failed login logged the typed username in clear, which can be personal data. | Only the length is logged. |
| Low | GitHub Actions were referenced by tag and container images by tag. | Actions pinned by commit SHA and images by digest. |
| Low | The Go module path still carried the previous account name. | Module path moved to the current owner. |
| Low | When the model returned an unknown category or urgency, the error log quoted the value, which could echo case text. | The error records only the value's length. |

## Accepted risks
- **Deploy role is broad inside the project's own namespace.** The CI deploy role has full Lambda, SQS and
  DynamoDB actions on resources whose names start with `cx-case-pipeline`, and may write inline policies on the
  project's function roles, with no permissions boundary. A compromised deploy could therefore grant a project
  function more access than it has today. Everything is limited to names with the project prefix, the role cannot
  change itself, the plan role or the OIDC provider, and it can only be assumed by the `prod` environment, which
  requires a manual approval on selected branches. Splitting the roles or adding a permissions boundary would add
  setup cost that is not justified for a demo.
- **Shared limits can be used up by an attacker.** The per-route throttles, the global daily form cap and the
  daily model quotas are global, not per visitor. A determined attacker can exhaust them and block legitimate
  submissions or the agent login for a while. This is chosen on purpose: availability is traded for a hard ceiling
  on cost.
- **The event bus trusts its IAM policy.** The `source` field of an event is chosen by the sender, so it is a
  consistency check, not authentication. Who can put events on the shared bus is controlled by IAM in the account.
- **Expiry is best effort.** DynamoDB deletes expired items in the background, usually within a day or two, and
  reads do not filter on expiry, so a case can stay readable by logged-in agents after its 24 hours are up.
- **Password hashing cost.** The agent password uses PBKDF2-SHA256 with 100,000 iterations, below current
  guidance for offline cracking. The hash lives in SSM, the login is rate limited and sits behind Cloudflare
  Access, and the password is set by the owner through a prompt that never echoes it.
- **The CI plan role reads account metadata.** It uses the AWS `ReadOnlyAccess` policy, so a pull-request workflow
  can read account configuration. Only pull requests from this repository get the role, and only the owner pushes.
- **Model-chosen IDs are not cross-checked.** The model may return an account or order ID that matches the format
  but was not confirmed by a tool, which can change a case's routing label. The result is a team assignment, never
  an automatic reply to the customer, and low confidence still goes to a person.

- **No Cloudflare Bot Fight Mode.** It applies to the whole domain and cannot be bypassed per path on the plan in
  use, so it would also block legitimate machine clients such as signed webhook senders. Automated traffic is
  bounded instead by a Cloudflare rate-limiting rule on `/v1/*`, API Gateway throttles and the application limits
  above.

## Reporting a vulnerability
Please report security problems privately to the repository owner rather than posting details publicly
(GitHub private vulnerability reporting, or the contact on the owner's profile). Include what you found,
how to reproduce it and the impact. Reports are answered on a best-effort basis.
