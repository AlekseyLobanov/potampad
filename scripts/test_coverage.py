"""Regression tests for the fail-closed coverage gate."""

import contextlib
import io
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

from coverage import Coverage, audit, parse_profile


class CoverageTests(unittest.TestCase):
    def test_exact_threshold(self):
        self.assertTrue(Coverage(7, 10).passes())
        self.assertFalse(Coverage(6999, 10000).passes())
        self.assertFalse(Coverage(0, 0).passes())

    def test_weighted_statements(self):
        profile = parse_profile(
            "mode: atomic\n"
            "example.com/project/pkg/file.go:1.1,2.1 7 1\n"
            "example.com/project/pkg/file.go:3.1,4.1 3 0\n"
        )
        self.assertEqual(profile, {"example.com/project/pkg": Coverage(7, 10)})

    def test_high_total_does_not_hide_low_package(self):
        profile = {"a": Coverage(100, 100), "b": Coverage(6, 10)}
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertFalse(audit(profile, {"a", "b"}))

    def test_missing_package(self):
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertFalse(audit({"a": Coverage(1, 1)}, {"a", "b"}))

    def test_passing_packages(self):
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertTrue(audit({"a": Coverage(7, 10), "b": Coverage(8, 10)}, {"a", "b"}))

    def test_malformed_profile(self):
        for text in ("", "mode: invalid\n", "mode: atomic\ninvalid\n"):
            with self.subTest(text=text), self.assertRaises(ValueError):
                parse_profile(text)

    def test_conflicting_statement_counts_for_same_block(self):
        with self.assertRaises(ValueError):
            parse_profile("mode: atomic\n"
                          "example.com/project/pkg/file.go:1.1,2.1 1 1\n"
                          "example.com/project/pkg/file.go:1.1,2.1 2 1\n")

    def test_same_location_samples_count_statements_once(self):
        for mode in ("set", "count", "atomic"):
            with self.subTest(mode=mode):
                profile = parse_profile(
                    f"mode: {mode}\n"
                    "example.com/project/pkg/file.go:1.1,2.1 7 0\n"
                    "example.com/project/pkg/file.go:1.1,2.1 7 1\n"
                    "example.com/project/pkg/file.go:1.1,2.1 7 1\n"
                    "example.com/project/pkg/file.go:3.1,4.1 3 0\n"
                )
                self.assertEqual(profile, {"example.com/project/pkg": Coverage(7, 10)})

    def test_native_go_shared_package_profile_preserves_package_thresholds(self):
        # go tool cover merges repeated samples for one source location. The
        # global 80% below must still fail our per-package 70% gate: shared=2/3.
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            files = {
                "go.mod": "module example.invalid/coverfixture\n\ngo 1.20\n",
                "shared/choose.go": "package shared\nfunc Choose(v bool) int { if v { return 1 }; return 2 }\n",
            }
            for package, function in (("a", "F"), ("b", "G")):
                files[f"{package}/{package}.go"] = (
                    f'package {package}\nimport "example.invalid/coverfixture/shared"\n'
                    f"func {function}() int {{ return shared.Choose(true) }}\n")
                files[f"{package}/{package}_test.go"] = (
                    f'package {package}\nimport "testing"\n'
                    f"func TestCall(t *testing.T) {{ if {function}() != 1 {{ t.Fatal(\"value\") }} }}\n")
            for name, data in files.items():
                path = root/name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(data)
            env = {**os.environ, "GOWORK": "off", "GOTOOLCHAIN": "local", "GOPROXY": "off"}
            subprocess.run(["go", "test", "-count=1", "-coverpkg=./...", "-covermode=atomic",
                            "-coverprofile=profile.out", "./a", "./b"], cwd=root, env=env,
                           capture_output=True, check=True, timeout=120)
            native = subprocess.run(["go", "tool", "cover", "-func=profile.out"], cwd=root,
                                    env=env, capture_output=True, check=True, timeout=30)
            self.assertRegex(native.stdout.decode(), r"total:\s+\(statements\)\s+80\.0%")
            profile = parse_profile((root/"profile.out").read_text())
            self.assertEqual(profile, {
                "example.invalid/coverfixture/a": Coverage(1, 1),
                "example.invalid/coverfixture/b": Coverage(1, 1),
                "example.invalid/coverfixture/shared": Coverage(2, 3),
            })
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertFalse(audit(profile, set(profile)))

    def test_unexpected_package(self):
        with self.assertRaises(ValueError):
            audit({"extra": Coverage(1, 1)}, {"expected"})

    def test_empty_package_list(self):
        with self.assertRaises(ValueError):
            audit({}, set())


if __name__ == "__main__":
    unittest.main()
