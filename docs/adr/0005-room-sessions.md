# ADR 0005 · Room capabilities and sessions

A room has one initial reviewer capability. An existing reviewer can create
additional capabilities. Only digests are stored. Room entry exchanges a
capability for a room-scoped session and promotes an eligible existing
participant in place. Sessions expire and can be revoked independently of the
participant record.

Browser sessions use HttpOnly SameSite cookies scoped to the room API.
Browser mutations check the configured public Origin and a custom request
header. The JSON API offers bearer tokens only when explicitly requested and
keeps cookie credentials out of bearer responses. Trusted proxy headers are
disabled at this stage.

Session cookies use Secure by default. A loopback public origin supports local
development over HTTP. Other public origins require HTTPS unless the operator
explicitly enables `server.allow_insecure_http`. This deployment-only flag
defaults to false and logs a warning at startup when enabled. Cookies omit
Secure only for an opted-in HTTP public origin.

An access token does not grant another participant's editor client. Bootstrap
creates a new client and records its initial text and event floor together.
Guest sessions lose access to room data after closure. The closed-session
status remains readable. A reviewer can still issue a fresh link.

## Subsequent changes

Operators can now configure trusted proxy addresses explicitly. See
[browser access and reverse proxy](../operations.md#browser-access-and-reverse-proxy)
for the current configuration and forwarding rules.
