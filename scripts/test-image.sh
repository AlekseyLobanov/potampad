#!/bin/sh
set -eu
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
repo=$(CDPATH='' cd "$(dirname "$0")/.." && pwd)
for name in backend frontend; do
    mkdir "$work/$name"
    git -C "$work/$name" init -q
    git -C "$work/$name" -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm initial
done
fe=$(git -C "$work/frontend" rev-parse HEAD)
printf '%s\n' "$fe" > "$work/backend/frontend.lock"
printf '0.1.0\n' > "$work/backend/VERSION"
git -C "$work/backend" add .
git -C "$work/backend" -c user.name=test -c user.email=test@example.invalid commit -qm lock
"$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run
be=$(git -C "$work/backend" rev-parse HEAD)
POTAMPAD_EXPECTED_BACKEND_SHA="$be" POTAMPAD_EXPECTED_FRONTEND_SHA="$fe" "$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run
if POTAMPAD_EXPECTED_BACKEND_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa "$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run; then exit 1; fi
if POTAMPAD_EXPECTED_FRONTEND_SHA=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb "$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run; then exit 1; fi
if "$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run --frontend 123; then exit 1; fi
git -C "$work/frontend" -c user.name=test -c user.email=test@example.invalid commit --allow-empty -qm changed
if "$repo/scripts/image.sh" release "$work/backend" "$work/frontend" --dry-run; then exit 1; fi
"$repo/scripts/image.sh" private "$work/backend" "$work/frontend" --dry-run
touch "$work/frontend/untracked"
if "$repo/scripts/image.sh" private "$work/backend" "$work/frontend" --dry-run; then exit 1; fi
