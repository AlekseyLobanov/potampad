# ADR 0023 · Installation history signatures

## Context

History files and Classroom archives must establish provenance offline while
preserving the exact writer output and the existing export authorization. The
writer already emits the complete journal incrementally. An additional full
serialized copy would increase the cost of large exports. Browser clients have
Web Crypto Ed25519 verification in supported secure contexts.

## Decision

Use Ed25519 over a SHA-256 digest of a domain-separated byte representation.
The profile is version 1 and has the unique identifier `Ed25519-SHA256`. This
is the PotamPad signature profile, distinct from Ed25519ph and JWS. Sign the
complete object before appending its signature. Hash incrementally alongside
serialization using the Go standard library. The exported `signature` has
only `alg`, `kid` and `value`, in that order. The exact byte profile is in
[portable history](../../api/history.md#signature-profile-v1).

The key belongs to the installation. Configuration explicitly enables a
PKCS#8 PEM Ed25519 private key file. The ID is the lowercase SHA-256 digest of
the raw public key. An installation can trust old PKIX PEM public keys while
using a new private key or issuing unsigned exports. Startup rejects an
inconsistent configuration and missing or malformed key files. Key material is
loaded once. Public keys are embedded into the viewer HTML served by the
installation and the downloadable standalone viewer. Imported files cannot
influence this trust set. Installation operators obtain and distribute viewer
copies through a trusted channel.

Classroom signs each room history after its common snapshot time has been
set, using the same profile as other history exports. Manifest sizes and
hashes therefore cover the signed member bytes. The separately signed manifest
uses `potampad-classroom/v1/` as its domain. It retains `format_version: 1` and
adds an optional final `signature` field. The manifest's documented structure
permits additive fields. Manifest consumers that require integrity need to
verify the signature and the exact complete member inventory. Each extracted
history can be independently verified and replayed.

## Consequences

Without a configured private key, exports remain unsigned. Removing a signature
leaves an unsigned file and cannot yield a verified file. Verification requires
trusted viewer delivery and a supported cryptographic context. Replay validation
is independent of the signature result. The signature attests to issuance and
integrity of the bytes. It does not establish participant identity or encrypt
the file. An offline viewer learns changes to trust only on replacement. See
[operations](../operations.md#history-signing) for key management.
