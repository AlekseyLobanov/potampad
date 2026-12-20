# ADR 0010 · Room capabilities and sessions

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

Session cookies always use Secure. A loopback public origin supports local
development over HTTP. Other public origins require HTTPS.

An access token does not grant another participant's editor client. Bootstrap
creates a new client and records its initial text and event floor together.
Guest sessions lose access to room data after closure. The closed-session
status remains readable. A reviewer can still issue a fresh link.
