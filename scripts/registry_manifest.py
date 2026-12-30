"""Read-only GHCR manifest lookup distinguishing absent tags from access failure."""
import argparse
import base64
import hashlib
import json
import os
import re
import sys
import urllib.error
import urllib.parse
import urllib.request

REPOSITORY = "alekseylobanov/potampad"
MEDIA_TYPES = ", ".join((
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.oci.image.manifest.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
    "application/vnd.docker.distribution.manifest.v2+json",
))


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def lookup(ref, credentials=None, allow_missing=False, allow_missing_repository=False, opener=None):
    if opener is None:
        opener = urllib.request.build_opener(NoRedirect()).open
    if not re.fullmatch(r"[a-zA-Z0-9._:-]+", ref):
        raise ValueError("invalid registry reference")
    headers = {}
    if credentials:
        headers["Authorization"] = "Basic " + base64.b64encode(credentials.encode()).decode()
    query = urllib.parse.urlencode({"service": "ghcr.io", "scope": f"repository:{REPOSITORY}:pull"})
    request = urllib.request.Request("https://ghcr.io/token?" + query, headers=headers)
    with opener(request, timeout=30) as response:
        token = json.load(response)["token"]
    request = urllib.request.Request(
        f"https://ghcr.io/v2/{REPOSITORY}/manifests/{urllib.parse.quote(ref, safe=':')}",
        headers={"Authorization": "Bearer " + token, "Accept": MEDIA_TYPES})
    try:
        with opener(request, timeout=30) as response:
            data = response.read()
            digest = response.headers.get("Docker-Content-Digest")
    except urllib.error.HTTPError as error:
        if error.code == 404 and allow_missing and credentials:
            codes = {entry.get("code") for entry in json.load(error).get("errors", [])}
            allowed = {"MANIFEST_UNKNOWN"}
            if allow_missing_repository:
                allowed.add("NAME_UNKNOWN")
            if codes and codes <= allowed:
                return None
        raise
    actual = "sha256:" + hashlib.sha256(data).hexdigest()
    if digest != actual or (ref.startswith("sha256:") and ref != actual):
        raise ValueError("registry manifest digest mismatch")
    return actual


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("reference")
    parser.add_argument("--allow-missing", action="store_true")
    parser.add_argument("--anonymous", action="store_true")
    parser.add_argument("--allow-missing-repository",action="store_true")
    args = parser.parse_args()
    try:
        credentials = None if args.anonymous else os.environ["GITHUB_ACTOR"] + ":" + os.environ["GH_TOKEN"]
        digest = lookup(args.reference, credentials, args.allow_missing, args.allow_missing_repository)
        if digest:
            print(digest)
    except (ValueError, KeyError, OSError, TypeError):
        sys.exit("GHCR manifest lookup failed")


if __name__ == "__main__":
    main()
