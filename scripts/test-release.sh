#!/bin/sh
set -eu
cd "$(dirname "$0")"
python3 -m unittest test_release_policy.py test_promotion.py test_registry_manifest.py test_release_environment.py
