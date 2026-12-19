# API contract starter

`openapi.json` records all 26 agreed `/api/v1` routes. Their planned role is in
`x-planned-access`. Only capabilities works; all room endpoints return 501.
Before M1, add real request/response schemas, security schemes and error types.
The synchronization protocol is not implemented. WebSocket/SSE routes do not
upgrade or stream yet. The public backend must never expose reviewer-only data
through a participant route; stub handlers have no access to domain data.
