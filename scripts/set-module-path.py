#!/usr/bin/env python3
"""Change the Go module and its internal imports before first publication."""
import argparse
import pathlib
import re

ROOT = pathlib.Path(__file__).resolve().parent.parent

def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("module", help="New Go module path, e.g. git.example.org/team/potampad-backend")
    args = parser.parse_args()
    if not re.fullmatch(r"[A-Za-z0-9._~/-]+", args.module) or "/" not in args.module or args.module.startswith("/"):
        parser.error("expected a Go module path, not a URL")
    gomod = ROOT / "go.mod"
    old = re.search(r"^module\s+(\S+)", gomod.read_text(), re.M)
    if old is None:
        raise SystemExit("go.mod has no module directive")
    old_path = old.group(1)
    if old_path == args.module:
        return
    files = [gomod, *ROOT.glob("cmd/**/*.go"), *ROOT.glob("internal/**/*.go"), *ROOT.glob("logging/**/*.go")]
    for path in files:
        original = path.read_text()
        updated = original.replace(old_path, args.module)
        if updated != original:
            path.write_text(updated)
    print("Module and imports updated; run make tidy, review and commit.")

if __name__ == "__main__":
    main()
