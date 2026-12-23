// Package webui embeds frontend assets with an independent backend fallback.
// It validates current and retained public runtime manifests and immutable asset
// identities. Storage consumes those validated descriptors to pin room profiles;
// transport exposes available profiles and public assets. Private room blocks and
// datasets belong to authorized storage/transport routes and are never served here.
package webui
