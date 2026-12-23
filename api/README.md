# API contract starter

`openapi.json` records all 26 agreed `/api/v1` routes. Their planned role is in
`x-planned-access`. Only capabilities works; all room endpoints return 501.
Before M1, add real request/response schemas, security schemes and error types.
The synchronization protocol is not implemented. WebSocket/SSE routes do not
upgrade or stream yet. The public backend must never expose reviewer-only data
through a participant route; stub handlers have no access to domain data.

Administrative settings validation uses HTTP 400 and the existing
`invalid_request` code. `error.details.issues` contains objects with `field`
(the editable dotted key), `message` and `hint`. Clients should preserve the
draft and display these next to fields and in a linked summary. No submitted
values or credentials are included in issues. The editable
`context_tracking_enabled` boolean applies only to newly created rooms;
`null` inherits the server configuration like other settings overrides.
