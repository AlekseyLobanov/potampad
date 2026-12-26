#!/usr/bin/env python3
"""Enforce statement-weighted coverage for each expected Go package."""

import argparse
import re
import sys
from dataclasses import dataclass
from pathlib import Path

MIN_PERCENT = 70
BLOCK = re.compile(r"^(.+):\d+\.\d+,\d+\.\d+ (\d+) (\d+)$")


@dataclass
class Coverage:
    covered: int = 0
    total: int = 0

    def passes(self) -> bool:
        return self.total > 0 and self.covered * 100 >= MIN_PERCENT * self.total

    def __str__(self) -> str:
        if self.total == 0:
            return "no statements"
        return f"{100 * self.covered / self.total:.2f}% ({self.covered}/{self.total})"


def parse_profile(text: str) -> dict[str, Coverage]:
    lines = text.splitlines()
    if not lines or lines[0] not in {"mode: set", "mode: count", "mode: atomic"}:
        raise ValueError("missing or invalid Go coverage header")
    result: dict[str, Coverage] = {}
    samples: dict[str, tuple[str, int, int]] = {}
    for number, line in enumerate(lines[1:], 2):
        match = BLOCK.fullmatch(line)
        if match is None:
            raise ValueError(f"invalid coverage block on line {number}: {line!r}")
        filename, statements, count = match.groups()
        block = line.rsplit(" ", 2)[0]
        weight, executions = int(statements), int(count)
        if block in samples:
            _, previous_weight, previous_count = samples[block]
            if weight != previous_weight:
                raise ValueError(f"conflicting statement count on line {number}")
            # Match go tool cover: one statement denominator per location,
            # even when separate instrumented test binaries emit that location.
            executions = previous_count | executions if lines[0] == "mode: set" else previous_count + executions
        samples[block] = (filename, weight, executions)
    for filename, weight, executions in samples.values():
        package, separator, _ = filename.rpartition("/")
        if not separator:
            raise ValueError(f"missing package in {filename!r}")
        coverage = result.setdefault(package, Coverage())
        coverage.total += weight
        if executions > 0:
            coverage.covered += weight
    return result


def audit(profile: dict[str, Coverage], packages: set[str]) -> bool:
    if not packages:
        raise ValueError("empty package list")
    unexpected = profile.keys() - packages
    if unexpected:
        raise ValueError(f"unexpected packages in coverage: {', '.join(sorted(unexpected))}")
    passed = True
    total = Coverage()
    for package in sorted(packages):
        coverage = profile.get(package, Coverage())
        ok = coverage.passes()
        passed = passed and ok
        total.covered += coverage.covered
        total.total += coverage.total
        print(f"{'PASS' if ok else 'FAIL'} {package}: {coverage}")
    print(f"Total: {total}; minimum per package: {MIN_PERCENT}%")
    return passed


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("profile", type=Path)
    parser.add_argument("packages", help="Whitespace-separated output of go list ./...")
    args = parser.parse_args()
    try:
        profile = parse_profile(args.profile.read_text(encoding="utf-8"))
        return 0 if audit(profile, set(args.packages.split())) else 1
    except (OSError, ValueError) as error:
        print(f"coverage: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
