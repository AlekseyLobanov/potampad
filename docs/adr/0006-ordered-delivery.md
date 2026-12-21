# ADR 0006 · Ordered delivery and presence

WebSocket and POST use the same validated, transactional batch service.
WebSocket sends an acknowledgment separately from the durable event. Both
WebSocket and SSE consume the SQL journal after the application's applied
event cursor. A process-local notification wakes subscribers. Periodic
journal reads cover missed notifications. Streams use bounded frame sizes
and write deadlines.

The WebSocket handler validates the configured public Origin for browser
sessions before upgrading. An authorized bearer client can connect without
a browser Origin. Commands stay scoped to the editor client that opened the
stream. The transport uses the pinned coder/websocket dependency.

Presence is ephemeral and scoped by participant and editor client. A newer
connection generation supersedes a prior generation for that editor client.
The room counts distinct active participants. Selection updates and disconnect
notices omit durable cursors.

WS, SSE, polling and new edit batches share the participant limit. A new
batch reserves presence capacity after validation and before its SQL commit.
Presence holds no lock during the commit. The reservation keeps the place
through a concurrent disconnect or TTL expiry. A successful standalone HTTP
write creates or renews a presence entry for one TTL. A failed write leaves
no new entry. Receipt reads and matching repeats of accepted batches do
not reserve a place.
