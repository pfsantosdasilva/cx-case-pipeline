# Event contracts

JSON Schemas (draft 2020-12) for the EventBridge `detail` object of each event on the bus `cx-bus`.
`samples/` holds one valid example per event (used by `make emit-*`). Validate in Go with
`contracts.Validate(eventName, detail)`; the validator supports only the schema subset these files use and rejects
unknown keywords at load time.

| Event (`detail-type`) | Direction | `source` |
| --- | --- | --- |
| `incident.detected` | inbound | `cx.incident-service` |
| `handoff.requested` | inbound | `cx.chat-handoff` |
| `case.classified` | outbound | `cx.case-pipeline` |
| `case.resolved` | outbound | `cx.case-pipeline` |

Rules: every event has a required `event_id` (consumers dedupe on it), timestamps are RFC 3339 strings, free text
has `maxLength`, and `additionalProperties` is `false`.
