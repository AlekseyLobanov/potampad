# Field-level settings validation

Administrative settings errors carry a public list of `field`, `message` and
`hint` under `error.details.issues`. Validation collects independent problems
before rejecting an update. A rejected update is atomic and does not advance
the settings version. Existing `invalid_request` codes remain compatible.

Messages describe constraints and recovery without echoing attempted values,
credentials or internal exception text. The UI keeps its draft, opens the
relevant section and focuses the first invalid field. Unrecognized errors have
an actionable generic recovery message.

`context_tracking_enabled` is an editable default for new rooms, inheriting
TOML/environment unless overridden through administration. The room snapshot
remains immutable; editing this default does not enable tracking in existing
rooms. Verification secrets remain deployment-only and are never editable or
returned by the settings API.
