#!/bin/sh
set -eu

revision=${BACKEND_BUILD_HASH:-}
if [ -z "$revision" ]; then
    exec "$@" ./cmd/potampad
fi

if [ "$revision" != unknown ]; then
    hash=${revision%-dirty}
    case "$hash" in
        ????????) case "$hash" in
            *[!0-9a-f]*) printf 'Invalid backend build hash.\n' >&2; exit 2 ;;
        esac ;;
        *) printf 'Invalid backend build hash.\n' >&2; exit 2 ;;
    esac
fi

overlay_dir=$(mktemp -d /tmp/potampad-build.XXXXXX)
trap 'rm -rf "$overlay_dir"' EXIT
printf 'package logging\n\nconst buildHash = "%s"\n' "$revision" > "$overlay_dir/build_stamp.go"
printf '{"Replace":{"logging/build_stamp.go":"%s/build_stamp.go"}}\n' "$overlay_dir" > "$overlay_dir/overlay.json"
"$@" -overlay "$overlay_dir/overlay.json" ./cmd/potampad
