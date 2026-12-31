# PotamPad HTTP API

Use [OpenAPI](openapi.json) for request and response schemas, security
requirements and error codes. [Examples](examples/) cover room sessions,
history, execution and management. For a first installation, follow the
[Compose quick start](../README.md#quick-start-with-docker-compose).

## Discover the server

```sh
curl -fsS http://localhost:8080/api/v1/capabilities
```

Read `public_creation_enabled` before offering room creation. Inspect
`supported_protocol_versions` for room protocol negotiation and
`runtime_profiles` for available execution environments. The `/api/v1` HTTP
prefix, room protocol and product release version are independent.

Read the running build's public metadata without credentials:

```sh
curl -fsS http://localhost:8080/api/v1/version
```

The response contains `version`, `backend_commit`, `frontend_commit`,
`api_version`, and `supported_protocol_versions`. The release version and
source revisions come from the same embedded metadata as `potampad version
--json`; unavailable values are `null`. The response is non-cacheable.

A running server with room services reports `stage` as `v1` and
`room_operations_available` as `true`. An API-only build can still manage
rooms while exposing an empty runtime catalog.

## Create a local test room

Use a disposable local instance with public creation enabled and creation
verification disabled. This request creates a room. It prints only the HTTP
status because the response contains the reviewer URL and secret. Expect 201.

```sh
curl -sS -o /dev/null -w '%{http_code}\n' \
  -H 'Origin: http://localhost:8080' \
  -H 'X-PotamPad-CSRF: 1' \
  -H 'Content-Type: application/json' \
  --data '{"display_name":"Alex","language":"python"}' \
  http://localhost:8080/api/v1/rooms
```

For an interactive session, [create a room in the editor](../docs/usage.md).
A client that needs the response should retain credentials privately. Share
only the participant link with ordinary participants.

## Authentication and synchronization

- Browser mutations in cookie mode require the configured public Origin and
  `X-PotamPad-CSRF: 1`. Room and administrator sessions are separate. Request
  bearer mode explicitly when an API operation supports it.
- Join through `/api/v1/rooms/{alias}/join` or exchange a reviewer credential
  through `/api/v1/rooms/{alias}/reviewer`. A room session cannot authorize
  management operations.
- Create an editor client using `POST /api/v1/rooms/{alias}/clients`. Use the
  returned state as the starting point for synchronization. See
  [ordered delivery](../docs/adr/0006-ordered-delivery.md) and the
  [WebSocket and SSE examples](examples/v1.json). The web client also supports
  HTTP polling.
- Follow the negotiated room protocol when starting runs. See
  [execution examples](examples/execution.json) and [runtime profiles](classroom.md#runtime-profiles).
- See [portable history](history.md), [history examples](examples/history.json), [classroom operations](classroom.md)
  and [archive formats](downloads.md) for reviewer and management workflows.

## Administrative settings

Validation failures return HTTP 400 with `invalid_request`. Each entry in
`error.details.issues` contains the editable dotted `field`, a `message` and
a `hint`. Preserve the draft, display issues next to their fields and provide a
linked summary. Issues omit submitted values and credentials. A null override
restores inheritance. Changes to `context_tracking_enabled` affect new rooms.

## Reading the fixtures

The `capabilities` and `not_implemented` entries in [v1.json](examples/v1.json)
exercise a test router without room services. That router reports `scaffold`
and uses HTTP 501 for its unconnected handlers. See the
[contract tests](../internal/transport/contract_test.go) for the setup.
Use the running server's capabilities to determine availability.
