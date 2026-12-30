#!/bin/sh
set -eu

backend=${BACKEND_BUILD_HASH:-}
frontend=${FRONTEND_BUILD_HASH:-}
version=${POTAMPAD_BUILD_VERSION:-}
valid_hash() {
    hash=${1%-dirty}
    case "$hash" in
        ''|unknown) test "$1" = "$hash"; return ;;
        *[!0-9a-f]*) return 1 ;;
    esac
    test "${#hash}" -eq 40
}
valid_hash "$backend" && valid_hash "$frontend" || { echo 'Invalid build revision' >&2; exit 2; }
if [ -n "$version" ]; then
    case "$version" in *[!0-9.]*) exit 2 ;; esac
    printf '%s\n' "$version" | grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$' || exit 2
    test "${#backend}" -eq 40 && test "${#frontend}" -eq 40 || exit 2
fi
if [ -z "$backend$frontend$version" ]; then
    exec "$@" ./cmd/potampad
fi
overlay_dir=$(mktemp -d /tmp/potampad-build.XXXXXX)
trap 'rm -rf "$overlay_dir"' EXIT
printf 'package buildinfo\nconst (version = "%s"; backend = "%s"; frontend = "%s")\n' "$version" "$backend" "$frontend" > "$overlay_dir/stamp.go"
printf '{"Replace":{"internal/buildinfo/stamp.go":"%s/stamp.go"}}\n' "$overlay_dir" > "$overlay_dir/overlay.json"
"$@" -overlay "$overlay_dir/overlay.json" ./cmd/potampad
