"""Regression tests for the fail-closed coverage gate."""

import contextlib
import io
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

    def test_duplicate_block(self):
        line = "example.com/project/pkg/file.go:1.1,2.1 1 1\n"
        with self.assertRaises(ValueError):
            parse_profile("mode: atomic\n" + line + line)

    def test_unexpected_package(self):
        with self.assertRaises(ValueError):
            audit({"extra": Coverage(1, 1)}, {"expected"})

    def test_empty_package_list(self):
        with self.assertRaises(ValueError):
            audit({}, set())


if __name__ == "__main__":
    unittest.main()
