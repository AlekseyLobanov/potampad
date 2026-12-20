# How PotamPad handles an edit

The [CLI](../cmd/potampad) starts the application. [Configuration](../internal/config)
resolves TOML, environment variables and secrets. [Application wiring](../internal/app)
connects services to the database and HTTP server and manages shutdown.

1. [Transport](../internal/transport) accepts a WebSocket command or an HTTP
   request. The [room service](../internal/room) checks the session and the
   requested operation against room policy.
2. [Collaboration](../internal/collaboration) maps pending edits over accepted
   revisions in order. [ChangeSet handling](../internal/changeset) uses UTF-16
   positions to match CodeMirror. See the [sync decision](adr/0002-sync.md).
3. [Storage](../internal/storage) commits the document head, journal entries
   and history group changes together in SQLite or PostgreSQL. The database
   schema lives in [versioned migrations](../deploy/migrations).
4. Clients follow the journal over WebSocket or SSE. Notifications wake
   subscribers and a cursor lets them resume after disconnects. Participant
   presence is ephemeral. See [ordered delivery](adr/0006-ordered-delivery.md).

Reviewers can inspect earlier revisions, view [analytics](../internal/analytics)
and [export](../internal/export) a consistent slice of the journal. The
[web editor](https://github.com/AlekseyLobanov/potampad-frontend) keeps the
live document separate from the revision on screen.

[Web assets](../internal/webui) are embedded at compile time. The
`potampad_web` build tag selects the production bundle. The default build
serves an API landing page.
