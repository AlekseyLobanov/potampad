# Immutable runtime profiles and private dataset bindings

Classroom Python configurations pin a complete validated public runtime manifest.
The existing `profile_manifest` JSON column stores an internal envelope with
`manifest` (the original JSON bytes in a string) and `runtime` (its public
reference). This preserves the producer's JSON field order through PostgreSQL
JSONB and SQLite. Reads independently derive the descriptor and digest from
those bytes and reject a mismatched envelope. Assets are never replaced with a
new build merely because its profile name matches.

The runtime registry validates current aliases and retained digest manifests at
construction. It hashes each distinct asset identity once and indexes exact
asset membership. Later catalog and manifest reads check file existence and
length without hashing payloads again. This assumes immutable embedded build
bytes for the process lifetime. In-place mutation of a mutable filesystem is
unsupported; a deployment or restart constructs a new registry and revalidates
all bytes, including same-length corruption. Missing files fail availability
checks, and browsers independently verify downloaded hashes and lengths. A
stored pinned descriptor remains readable when assets disappear; execution
preparation fails closed. Prior Python manifests and every referenced asset
must be carried into subsequent builds. Ordinary Go uses the current build.

Private blocks and datasets are fetched through authorized execution/file reads,
never bootstrap, availability, public events or public digest-addressed routes.
Dataset hashes and lengths describe original bytes; bounded ingestion chooses
identity or gzip storage. Global blobs are referenced through explicit group or
room bindings; names and aggregate limits are checked against each effective
room. Mutation transactions lock the group before rooms, reauthorize management
credentials after waiting and reconcile deadlines before changing attachments.
First admission or closure freezes the applicable bindings. An opaque quoted
attachment version protects replacement and deletion, including an identical
PUT with a supplied stale precondition.

Typed v3 execution permission requires the prepared manifest digest, and typed
v2 validates it when supplied. Ordinary v2 requests omitting the additive field
retain their legacy response and execution behavior. This compatibility path
cannot prove that a legacy browser downloaded runtime assets; modern clients
prepare and verify their exact runtime before requesting permission.
