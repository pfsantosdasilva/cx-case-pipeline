# 0003. The model classifies, deterministic rules decide

## Context

An AI model can misread a case or be manipulated by the text of a case. Letting it choose the action would make
the outcome unpredictable and hard to audit.

## Decision

- The model (Amazon Bedrock, small model) only classifies: category, urgency, confidence and optional account
  and order IDs. Output is validated and capped in size.
- The model may call read-only lookup tools (account, order, recent incidents) during classification. There is
  no tool that changes data. Tool results are passed to the model as data, not as instructions.
- `internal/rules` is a pure function of the classification. The first matching rule wins:
  confidence below 0.70 goes to a human; outages route to SRE; high urgency goes to a human; confident billing
  questions (0.85 or more) get an automatic reply from a template; order questions with an order ID, technical
  issues and account issues are routed to a team; anything else goes to a human.
- A case is never auto-replied when the classification is uncertain. The rule set has a version recorded in the
  history.
- Every step is appended to the case history: what came in, what the model said, which rule applied, and the
  resulting status.

## Consequences

- Behaviour can be tested with table-driven tests and a deterministic fake model, without AWS.
- Changing a decision means changing a rule, not a prompt.
- The thresholds are constants in code; changing them needs a deploy.
- Announcing `case.classified` and `case.resolved` on the event bus is planned. The event schemas are in
  `contracts/events/`, but nothing publishes them yet.
