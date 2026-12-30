#!/bin/sh
# Build from committed public or explicitly selected private source trees.
set -eu
mode=${1:-}
backend=${2:-}
frontend=${3:-}
case "$mode" in release|private) ;; *) echo 'Usage: image.sh release|private BACKEND FRONTEND --dry-run|--tag TAG' >&2; exit 2 ;; esac
shift 3
case "${1:-}" in
    --dry-run) test "$#" -eq 1; dry_run=true ;;
    --tag) test "$#" -eq 2; tag=$2; dry_run=false ;;
    *) exit 2 ;;
esac
revision() {
    test "$(git -C "$1" rev-parse --show-toplevel)" = "$(cd "$1" && pwd -P)" || return 1
    test -z "$(git -C "$1" status --porcelain --untracked-files=normal)" || { echo 'Source tree is dirty' >&2; return 1; }
    sha=$(git -C "$1" rev-parse --verify HEAD)
    case "$sha" in *[!0-9a-f]*) return 1 ;; esac
    test "${#sha}" -eq 40
    printf '%s\n' "$sha"
}
be=$(revision "$backend")
fe=$(revision "$frontend")
test "${POTAMPAD_EXPECTED_BACKEND_SHA:-$be}" = "$be" || { echo 'Unexpected backend SHA' >&2; exit 1; }
test "${POTAMPAD_EXPECTED_FRONTEND_SHA:-$fe}" = "$fe" || { echo 'Unexpected frontend SHA' >&2; exit 1; }
version=
if [ "$mode" = release ]; then
    lock=$(git -C "$backend" show "$be:frontend.lock")
    test "$lock" = "$fe" || { echo 'Frontend checkout does not match frontend.lock' >&2; exit 1; }
    version=$(git -C "$backend" show "$be:VERSION")
    case "$version" in *[!0-9.]*) exit 2 ;; esac
    printf '%s\n' "$version" | grep -Eq '^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
fi
printf 'Backend: %s\nFrontend: %s\nVersion: %s\n' "$be" "$fe" "${version:-none}"
if "$dry_run"; then exit 0; fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/backend" "$work/frontend"
git -C "$backend" archive "$be" > "$work/backend.tar"
git -C "$frontend" archive "$fe" > "$work/frontend.tar"
tar -xf "$work/backend.tar" -C "$work/backend"
tar -xf "$work/frontend.tar" -C "$work/frontend"
docker buildx build --platform linux/amd64 --load --tag "$tag" \
    --build-context "frontend=$work/frontend" \
    --build-arg "BACKEND_BUILD_HASH=$be" --build-arg "FRONTEND_BUILD_HASH=$fe" \
    --build-arg "POTAMPAD_BUILD_VERSION=$version" "$work/backend"
